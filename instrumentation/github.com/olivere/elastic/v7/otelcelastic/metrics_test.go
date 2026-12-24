// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v7

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/olivere/elastic/v7"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// setupMetrics enables the instrumentation and points the duration histogram
// at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "elastic")
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	durationOnce = sync.Once{}
	duration = nil
	t.Cleanup(func() {
		durationOnce = sync.Once{}
		duration = nil
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

// durationPoints returns the db.client.operation.duration data points
// recorded so far, failing the test if the histogram does not match the
// semantic conventions.
func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != instrumentationName {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != "db.client.operation.duration" {
				continue
			}
			assert.Equal(t, "s", m.Unit)
			assert.Equal(t, "Duration of database client operations.", m.Description)
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "db.client.operation.duration must be a float64 histogram")
			for _, p := range h.DataPoints {
				assert.Equal(t, operationDurationBuckets(), p.Bounds)
			}
			return h.DataPoints
		}
	}
	return nil
}

func pointAttrs(p metricdata.HistogramDataPoint[float64]) map[string]any {
	return attrMap(p.Attributes.ToSlice())
}

// perform runs one request through both hooks.
func perform(opt elastic.PerformRequestOptions, resp *elastic.Response, err error) {
	ictx := hooktest.NewMockHookContext()
	BeforePerformRequest(ictx, nil, context.Background(), opt)
	AfterPerformRequest(ictx, resp, err)
}

func TestRequestRecordsDuration(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupMetrics(t)

	search := elastic.PerformRequestOptions{Method: "POST", Path: "/orders-2026.12.24/_search"}
	perform(search, &elastic.Response{StatusCode: 200}, nil)
	search.Path = "/orders-2026.12.25/_search"
	perform(search, &elastic.Response{StatusCode: 200}, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1, "searches of different indices share a data point")
	assert.Equal(t, uint64(2), points[0].Count)
	assert.Equal(t, map[string]any{
		"db.system.name":          "elasticsearch",
		"db.operation.name":       "search",
		"db.response.status_code": "200",
	}, pointAttrs(points[0]), "the index, method, path and transport are left out")

	require.Len(t, sr.Ended(), 2)
}

func TestBatchSizeIsNotOnTheMeasurement(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)

	body := `{"index":{"_index":"orders"}}` + "\n" + `{"a":1}` + "\n" +
		`{"index":{"_index":"orders"}}` + "\n" + `{"a":2}` + "\n"
	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk", Body: body},
		&elastic.Response{StatusCode: 200}, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	assert.Equal(t, "bulk", a["db.operation.name"])
	assert.NotContains(t, a, "db.operation.batch.size")
}

func TestFailedRequestsRecordErrorTypeAsOnTheSpan(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupMetrics(t)

	// An error response from the cluster.
	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk"},
		&elastic.Response{StatusCode: 429}, nil)
	// No response at all.
	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
		nil, errors.New("connection refused"))

	byOp := map[string]map[string]any{}
	for _, p := range durationPoints(t, reader) {
		a := pointAttrs(p)
		byOp[a["db.operation.name"].(string)] = a
	}
	require.Contains(t, byOp, "bulk")
	assert.Equal(t, "429", byOp["bulk"]["error.type"])
	assert.Equal(t, "429", byOp["bulk"]["db.response.status_code"])
	require.Contains(t, byOp, "search")
	assert.Equal(t, "*errors.errorString", byOp["search"]["error.type"])
	assert.NotContains(t, byOp["search"], "db.response.status_code", "there was no response")

	spans := sr.Ended()
	require.Len(t, spans, 2)
	for _, s := range spans {
		sa := attrMap(s.Attributes())
		ma := byOp[sa["db.operation.name"].(string)]
		assert.Equal(t, sa["error.type"], ma["error.type"], "error.type is set as on the span")
		assert.Equal(t, sa["db.response.status_code"], ma["db.response.status_code"])
	}
}

func TestMissingDocumentAndIgnoredStatusAreNotFailures(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)

	// Elasticsearch answers a Get of a missing document with {"found":false}.
	perform(elastic.PerformRequestOptions{Method: "GET", Path: "/orders/_doc/missing"},
		nil, &elastic.Error{Status: 404})
	// Exists asks PerformRequest to ignore a 404.
	perform(elastic.PerformRequestOptions{Method: "HEAD", Path: "/orders", IgnoreErrors: []int{404}},
		&elastic.Response{StatusCode: 404}, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 2)
	for _, p := range points {
		a := pointAttrs(p)
		assert.NotContains(t, a, "error.type", "%v is not a failure", a["db.operation.name"])
		assert.Equal(t, "404", a["db.response.status_code"])
	}
}

func TestDurationRecordedWhenNotSampled(t *testing.T) {
	initOnce = sync.Once{}
	tracer = nil
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)

	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
		&elastic.Response{StatusCode: 200}, nil)
	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/_bulk"},
		&elastic.Response{StatusCode: 503}, nil)

	assert.Empty(t, sr.Ended(), "no span is sampled")
	byOp := map[string]map[string]any{}
	for _, p := range durationPoints(t, reader) {
		a := pointAttrs(p)
		byOp[a["db.operation.name"].(string)] = a
	}
	require.Contains(t, byOp, "search", "an unsampled request is measured")
	require.Contains(t, byOp, "bulk")
	assert.Equal(t, "503", byOp["bulk"]["error.type"], "a failed request is measured as failed without a sampled span")
}

func TestDisabledRecordsNoDuration(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "elastic")

	perform(elastic.PerformRequestOptions{Method: "POST", Path: "/orders/_search"},
		&elastic.Response{StatusCode: 200}, nil)

	assert.Empty(t, durationPoints(t, reader))
}
