// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v7

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/olivere/elastic/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// setupTestMeter installs a meter provider the test can read. Call it after
// setupTestTracer, which resets the instrumentation, and before the hooks.
func setupTestMeter(t *testing.T, opts ...sdkmetric.Option) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(append(opts, sdkmetric.WithReader(reader))...)
	otel.SetMeterProvider(mp)
	t.Cleanup(func() { _ = mp.Shutdown(context.WithoutCancel(t.Context())) })
	return reader
}

func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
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

// performRequest runs the hooks the way an instrumented PerformRequest does.
func performRequest(opt elastic.PerformRequestOptions, resp *elastic.Response, err error) {
	ictx := hooktest.NewMockHookContext()
	BeforePerformRequest(ictx, nil, context.Background(), opt)
	AfterPerformRequest(ictx, resp, err)
}

func TestDuration_Attributes(t *testing.T) {
	missingIndex := &elastic.Error{
		Status:  404,
		Details: &elastic.ErrorDetails{Type: "index_not_found_exception"},
	}
	tests := []struct {
		name string
		opt  elastic.PerformRequestOptions
		resp *elastic.Response
		err  error
		want map[string]any
	}{
		{
			name: "success",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
			resp: &elastic.Response{StatusCode: 200},
			want: map[string]any{"db.operation.name": "search", "db.response.status_code": "200"},
		},
		{
			name: "error response",
			opt:  elastic.PerformRequestOptions{Method: "GET", Path: "/nope/_doc/1"},
			err:  missingIndex,
			want: map[string]any{
				"db.operation.name":       "get",
				"db.response.status_code": "404",
				"error.type":              "404",
			},
		},
		{
			name: "error status without an error",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk"},
			resp: &elastic.Response{StatusCode: 429},
			want: map[string]any{
				"db.operation.name":       "bulk",
				"db.response.status_code": "429",
				"error.type":              "429",
			},
		},
		{
			name: "no response",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
			err:  errors.New("connection refused"),
			want: map[string]any{"db.operation.name": "search", "error.type": "*errors.errorString"},
		},
		{
			name: "missing document is not a failure",
			opt:  elastic.PerformRequestOptions{Method: "GET", Path: "/orders/_doc/missing"},
			err:  &elastic.Error{Status: 404},
			want: map[string]any{"db.operation.name": "get", "db.response.status_code": "404"},
		},
		{
			name: "ignored status is not a failure",
			opt:  elastic.PerformRequestOptions{Method: "HEAD", Path: "/orders", IgnoreErrors: []int{404}},
			resp: &elastic.Response{StatusCode: 404},
			want: map[string]any{"db.operation.name": "exists", "db.response.status_code": "404"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setupTestTracer(t)
			reader := setupTestMeter(t)

			performRequest(tt.opt, tt.resp, tt.err)

			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			assert.Equal(t, uint64(1), points[0].Count)
			// The bucket boundaries the database semantic conventions recommend.
			assert.Equal(t, []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}, points[0].Bounds)
			tt.want["db.system.name"] = "elasticsearch"
			assert.Equal(t, tt.want, attrMap(points[0].Attributes.ToSlice()))
		})
	}
}

func TestDuration_CoversTheRequest(t *testing.T) {
	setupTestTracer(t)
	reader := setupTestMeter(t)

	opt := elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"}
	ictx := hooktest.NewMockHookContext()
	start := time.Now()
	BeforePerformRequest(ictx, nil, t.Context(), opt)
	requestStart := time.Now()
	time.Sleep(20 * time.Millisecond)
	requestTime := time.Since(requestStart)
	AfterPerformRequest(ictx, &elastic.Response{StatusCode: 200}, nil)
	elapsed := time.Since(start)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.GreaterOrEqual(t, points[0].Sum, requestTime.Seconds())
	assert.LessOrEqual(t, points[0].Sum, elapsed.Seconds())
}

func TestDuration_KeepsTheCallerContext(t *testing.T) {
	sr := setupTestTracer(t)
	type ctxKey struct{}
	var callerValue any
	var recordedSpan trace.SpanContext
	// The SDK passes the context of each measurement to the exemplar filter.
	setupTestMeter(t, sdkmetric.WithExemplarFilter(func(ctx context.Context) bool {
		callerValue = ctx.Value(ctxKey{})
		recordedSpan = trace.SpanContextFromContext(ctx)
		return true
	}))

	ictx := hooktest.NewMockHookContext()
	ctx := context.WithValue(t.Context(), ctxKey{}, "caller value")
	BeforePerformRequest(ictx, nil, ctx, elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"})
	AfterPerformRequest(ictx, &elastic.Response{StatusCode: 200}, nil)

	assert.Equal(t, "caller value", callerValue)
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, sr.Ended()[0].SpanContext(), recordedSpan)
}

func TestDuration_IndexesShareADataPoint(t *testing.T) {
	setupTestTracer(t)
	reader := setupTestMeter(t)

	for _, path := range []string{"/logs-2026.12.23/_search", "/logs-2026.12.24/_search"} {
		opt := elastic.PerformRequestOptions{Method: "POST", Path: path}
		performRequest(opt, &elastic.Response{StatusCode: 200}, nil)
	}

	points := durationPoints(t, reader)
	require.Len(t, points, 1, "the index name must not add data points")
	assert.Equal(t, uint64(2), points[0].Count)
}

func TestDuration_RecordedWhenSpanIsNotSampled(t *testing.T) {
	sr := setupTestTracer(t)
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.WithoutCancel(t.Context())) })
	reader := setupTestMeter(t)

	performRequest(elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"}, nil, errors.New("timeout"))

	assert.Empty(t, sr.Ended())
	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, "*errors.errorString", attrMap(points[0].Attributes.ToSlice())["error.type"])
}

func TestDuration_NotRecordedWhenDisabled(t *testing.T) {
	setupTestTracer(t)
	reader := setupTestMeter(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "elastic")

	performRequest(
		elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
		&elastic.Response{StatusCode: 200},
		nil,
	)

	assert.Empty(t, durationPoints(t, reader))
}

func TestDuration_BatchSizeIsNotOnTheMeasurement(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupTestMeter(t)

	body := `{"index":{"_index":"orders"}}` + "\n" + `{"a":1}` + "\n" +
		`{"index":{"_index":"orders"}}` + "\n" + `{"a":2}` + "\n"
	performRequest(elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk", Body: body},
		&elastic.Response{StatusCode: 200}, nil)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, int64(2), attrMap(spans[0].Attributes())["db.operation.batch.size"],
		"the span keeps the batch size")

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := attrMap(points[0].Attributes.ToSlice())
	assert.Equal(t, "bulk", a["db.operation.name"])
	assert.NotContains(t, a, "db.operation.batch.size", "each batch size would add a time series")
}

// The metric and the span must agree on whether a request failed and why.
func TestDuration_OutcomeMatchesTheSpan(t *testing.T) {
	tests := []struct {
		name string
		opt  elastic.PerformRequestOptions
		resp *elastic.Response
		err  error
	}{
		{
			name: "success",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
			resp: &elastic.Response{StatusCode: 200},
		},
		{
			name: "error response",
			opt:  elastic.PerformRequestOptions{Method: "GET", Path: "/nope/_doc/1"},
			err:  &elastic.Error{Status: 404, Details: &elastic.ErrorDetails{Type: "index_not_found_exception"}},
		},
		{
			name: "error status without an error",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk"},
			resp: &elastic.Response{StatusCode: 429},
		},
		{
			name: "no response",
			opt:  elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
			err:  errors.New("connection refused"),
		},
		{
			name: "missing document",
			opt:  elastic.PerformRequestOptions{Method: "GET", Path: "/orders/_doc/missing"},
			err:  &elastic.Error{Status: 404},
		},
		{
			name: "ignored status",
			opt:  elastic.PerformRequestOptions{Method: "HEAD", Path: "/orders", IgnoreErrors: []int{404}},
			resp: &elastic.Response{StatusCode: 404},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sr := setupTestTracer(t)
			reader := setupTestMeter(t)

			performRequest(tt.opt, tt.resp, tt.err)

			spans := sr.Ended()
			require.Len(t, spans, 1)
			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			span := attrMap(spans[0].Attributes())
			measurement := attrMap(points[0].Attributes.ToSlice())

			for _, key := range []string{"db.system.name", "db.operation.name", "error.type", "db.response.status_code"} {
				want, onSpan := span[key]
				got, onMeasurement := measurement[key]
				assert.Equal(t, onSpan, onMeasurement, "%s is on the span and the measurement, or on neither", key)
				assert.Equal(t, want, got, key)
			}
		})
	}
}
