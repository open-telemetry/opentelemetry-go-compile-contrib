// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package genai

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// newRecordingMeter runs initInstrumentation against an in-memory meter
// provider, so the tests see the histogram exactly as it is created in use.
func newRecordingMeter(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	previousProvider := otel.GetMeterProvider()
	previousTracer, previousDuration := tracer, operationDuration
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	initOnce = sync.Once{}
	initInstrumentation()
	t.Cleanup(func() {
		otel.SetMeterProvider(previousProvider)
		tracer, operationDuration = previousTracer, previousDuration
	})

	return reader
}

// durationPoints returns the recorded gen_ai.client.operation.duration points.
func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "gen_ai.client.operation.duration" {
				continue
			}
			assert.Equal(t, "s", m.Unit)
			hist, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			return hist.DataPoints
		}
	}
	return nil
}

func singleDurationPoint(t *testing.T, reader *sdkmetric.ManualReader) metricdata.HistogramDataPoint[float64] {
	t.Helper()

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	require.Equal(t, uint64(1), points[0].Count)
	return points[0]
}

func errorTypeOf(point metricdata.HistogramDataPoint[float64]) string {
	value, _ := point.Attributes.Value("error.type")
	return value.AsString()
}

func TestDuration_RecordedOnSuccess(t *testing.T) {
	reader := newRecordingMeter(t)

	roundTripThrough(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"responseId":"r","candidates":[{"finishReason":"STOP"}]}`)
	}, `{"contents":[],"generationConfig":{"maxOutputTokens":64}}`)

	point := singleDurationPoint(t, reader)
	assert.Equal(t, operationDurationBuckets(), point.Bounds)

	// Only low-cardinality attributes: no response id, token counts or
	// generation parameters.
	keys := make([]attribute.Key, 0, point.Attributes.Len())
	for _, kv := range point.Attributes.ToSlice() {
		keys = append(keys, kv.Key)
	}
	assert.ElementsMatch(t, []attribute.Key{
		"gen_ai.system", "gen_ai.provider.name", "gen_ai.operation.name",
		"gen_ai.request.model", "server.address", "server.port",
	}, keys)
}

func TestDuration_HTTPError(t *testing.T) {
	reader := newRecordingMeter(t)

	roundTripThrough(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
	}, `{}`)

	assert.Equal(t, "429", errorTypeOf(singleDurationPoint(t, reader)))
}

func TestDuration_TransportError(t *testing.T) {
	reader := newRecordingMeter(t)
	recorder := newRecordingTracer(t)
	transport := &otelTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}

	_, err := transport.RoundTrip(newBodyRequest(t, `{}`))
	require.Error(t, err)

	spanErrorType := attrsOf(t, singleSpan(t, recorder))["error.type"].AsString()
	require.NotEmpty(t, spanErrorType)
	assert.Equal(t, spanErrorType, errorTypeOf(singleDurationPoint(t, reader)))
}

func TestDuration_StreamRecordedWhenItEnds(t *testing.T) {
	reader := newRecordingMeter(t)
	const pause = 50 * time.Millisecond

	_, resp := streamThrough(t, func(w http.ResponseWriter, r *http.Request) {
		first, rest, _ := strings.Cut(geminiStream, "\r\n\r\n")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, first+"\r\n\r\n")
		_ = http.NewResponseController(w).Flush()
		time.Sleep(pause)
		_, _ = io.WriteString(w, rest)
	})
	assert.Empty(t, durationPoints(t, reader), "nothing is recorded while the stream is open")

	_, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	// Closing after EOF must not record a second measurement.
	point := singleDurationPoint(t, reader)
	assert.Empty(t, errorTypeOf(point))
	assert.GreaterOrEqual(t, point.Sum, pause.Seconds(), "the duration covers the whole stream")
}

func TestDuration_StreamAborted(t *testing.T) {
	reader := newRecordingMeter(t)

	_, resp := streamThrough(t, serveStream(geminiStream))
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, "stream_aborted", errorTypeOf(singleDurationPoint(t, reader)))
}

func TestDuration_StreamReadError(t *testing.T) {
	reader := newRecordingMeter(t)
	recorder := newRecordingTracer(t)
	transport := &otelTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(failingReader{})}, nil
	})}
	req := newBodyRequest(t, `{}`)
	req.URL.Path = "/v1beta/models/m:streamGenerateContent"

	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.Error(t, err)
	require.NoError(t, resp.Body.Close())

	spanErrorType := attrsOf(t, singleSpan(t, recorder))["error.type"].AsString()
	require.NotEmpty(t, spanErrorType)
	assert.Equal(t, spanErrorType, errorTypeOf(singleDurationPoint(t, reader)))
}

// The metric must not depend on trace sampling.
func TestDuration_RecordedWhenSpanIsNotSampled(t *testing.T) {
	reader := newRecordingMeter(t)
	tracer = sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())).Tracer("test")
	transport := &otelTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}

	resp, err := transport.RoundTrip(newBodyRequest(t, `{}`))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	singleDurationPoint(t, reader)
}

func TestDuration_UninstrumentedCallNotRecorded(t *testing.T) {
	reader := newRecordingMeter(t)
	transport := &otelTransport{base: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	req := newBodyRequest(t, `{}`)
	req.URL.Path = "/v1beta/models/m:countTokens"

	resp, err := transport.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Empty(t, durationPoints(t, reader))
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
