// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v5

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/opensearch-project/opensearch-go/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// setupTestMeter installs a meter provider the test can read. Call it after
// setupTestTracer, which resets the instrumentation, and before the hooks.
func setupTestMeter(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	return reader
}

func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "db.client.operation.duration" {
				continue
			}
			assert.Equal(t, instrumentationName, sm.Scope.Name)
			assert.Equal(t, "s", m.Unit)
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "db.client.operation.duration must be a float64 histogram")
			return h.DataPoints
		}
	}
	return nil
}

// doRequest runs the hooks the way an instrumented (*Client).Request does.
// The request has a relative URL, as opensearchapi builds it; the transport
// fills in the node on the request that resp carries.
func doRequest(t *testing.T, method, path string, resp *http.Response, err error) {
	t.Helper()
	req, rerr := http.NewRequestWithContext(context.Background(), method, path, http.NoBody)
	require.NoError(t, rerr)
	ictx := hooktest.NewMockHookContext((*opensearch.Client)(nil), req)
	BeforeRequest(ictx, nil, req)
	AfterRequest(ictx, resp, err)
}

func sentTo(rawURL string, status int) *http.Response {
	u, _ := url.Parse(rawURL)
	return &http.Response{StatusCode: status, Request: &http.Request{URL: u}}
}

func TestDuration_Attributes(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		resp   *http.Response
		err    error
		want   map[string]any
	}{
		{
			name:   "success",
			method: http.MethodPost,
			path:   "/orders/_search",
			resp:   sentTo("https://node1.example:9201/orders/_search", 200),
			want: map[string]any{
				"db.system.name":          "opensearch",
				"db.operation.name":       "search",
				"db.response.status_code": "200",
				"server.address":          "node1.example",
				"server.port":             int64(9201),
			},
		},
		{
			name:   "error status",
			method: http.MethodPost,
			path:   "/_bulk",
			resp:   sentTo("http://localhost:9200/_bulk", 429),
			want: map[string]any{
				"db.system.name":          "opensearch",
				"db.operation.name":       "bulk",
				"db.response.status_code": "429",
				"error.type":              "429",
				"server.address":          "localhost",
				"server.port":             int64(9200),
			},
		},
		{
			name:   "transport error",
			method: http.MethodGet,
			path:   "/orders/_doc/1",
			err:    errors.New("connection refused"),
			want: map[string]any{
				"db.system.name":    "opensearch",
				"db.operation.name": "get",
				"error.type":        "*errors.errorString",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestTracer(t)
			reader := setupTestMeter(t)
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "opensearch")

			doRequest(t, tt.method, tt.path, tt.resp, tt.err)

			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			assert.Equal(t, uint64(1), points[0].Count)
			assert.GreaterOrEqual(t, points[0].Sum, 0.0)
			got := attrMap(points[0].Attributes.ToSlice())
			assert.Equal(t, tt.want, got, "the index must not be a metric attribute")
		})
	}
}

func TestDuration_RecordedWhenSpanNotSampled(t *testing.T) {
	setupTestTracer(t)
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupTestMeter(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "opensearch")

	doRequest(t, http.MethodGet, "/orders/_doc/1", sentTo("http://localhost:9200/orders/_doc/1", 200), nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
}

func TestDuration_BucketBoundaries(t *testing.T) {
	setupTestTracer(t)
	reader := setupTestMeter(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "opensearch")

	doRequest(t, http.MethodGet, "/_cluster/health", sentTo("http://localhost:9200/_cluster/health", 200), nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, operationDurationBuckets(), points[0].Bounds)
}

func TestDuration_NotRecordedWhenDisabled(t *testing.T) {
	setupTestTracer(t)
	reader := setupTestMeter(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "opensearch")

	doRequest(t, http.MethodGet, "/orders/_doc/1", sentTo("http://localhost:9200/orders/_doc/1", 200), nil)

	assert.Empty(t, durationPoints(t, reader))
}

func TestDuration_ExemplarLinksTheClientSpan(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupTestMeter(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "opensearch")

	doRequest(t, http.MethodGet, "/orders/_doc/1", sentTo("http://localhost:9200/orders/_doc/1", 200), nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	require.NotEmpty(t, points[0].Exemplars, "the measurement must carry the span context")
	require.Len(t, sr.Ended(), 1)
	spanCtx := sr.Ended()[0].SpanContext()
	traceID, spanID := spanCtx.TraceID(), spanCtx.SpanID()
	assert.Equal(t, traceID[:], points[0].Exemplars[0].TraceID)
	assert.Equal(t, spanID[:], points[0].Exemplars[0].SpanID)
}
