// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

func setupTestTracer(t *testing.T) (*tracetest.SpanRecorder, *sdktrace.TracerProvider) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return sr, tp
}

func setupTestMeter(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	return reader
}

func TestServeHTTPRecordsMetrics(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	setupTestTracer(t)
	reader := setupTestMeter(t)

	req := httptest.NewRequest(http.MethodPost, "http://example.com/path", nil)
	req.ContentLength = 12
	ctx := hooktest.NewMockHookContext()
	BeforeServeHTTP(ctx, nil, httptest.NewRecorder(), req)
	w, ok := ctx.GetParam(responseWriterIndex).(http.ResponseWriter)
	require.True(t, ok)
	w.WriteHeader(http.StatusCreated)
	_, err := w.Write([]byte("response"))
	require.NoError(t, err)
	AfterServeHTTP(ctx)

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	metrics := make(map[string]metricdata.Metrics)
	for _, scope := range got.ScopeMetrics {
		for _, metric := range scope.Metrics {
			metrics[metric.Name] = metric
		}
	}

	requestSize, ok := metrics["http.server.request.body.size"].Data.(metricdata.Histogram[int64])
	require.True(t, ok)
	require.Len(t, requestSize.DataPoints, 1)
	assert.Equal(t, int64(12), requestSize.DataPoints[0].Sum)

	responseSize, ok := metrics["http.server.response.body.size"].Data.(metricdata.Histogram[int64])
	require.True(t, ok)
	require.Len(t, responseSize.DataPoints, 1)
	assert.Equal(t, int64(len("response")), responseSize.DataPoints[0].Sum)

	duration, ok := metrics["http.server.request.duration"].Data.(metricdata.Histogram[float64])
	require.True(t, ok)
	require.Len(t, duration.DataPoints, 1)
	assert.Equal(t, uint64(1), duration.DataPoints[0].Count)

	active, ok := metrics["http.server.active_requests"].Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, active.DataPoints, 1)
	assert.Equal(t, int64(0), active.DataPoints[0].Value)
}

func TestServeHTTPRecordsResponseSizeForServeContent(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	setupTestTracer(t)
	reader := setupTestMeter(t)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/file", nil)
	ctx := hooktest.NewMockHookContext()
	// net/http's own writer implements io.ReaderFrom, so http.ServeContent
	// writes the body through the wrapper's ReadFrom fast path, not Write.
	BeforeServeHTTP(ctx, nil, &mockReaderFrom{ResponseWriter: httptest.NewRecorder()}, req)
	w, ok := ctx.GetParam(responseWriterIndex).(http.ResponseWriter)
	require.True(t, ok)
	r, ok := ctx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	http.ServeContent(w, r, "file.txt", time.Time{}, strings.NewReader("file contents"))
	AfterServeHTTP(ctx)

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	var responseSize metricdata.Histogram[int64]
	for _, scope := range got.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == "http.server.response.body.size" {
				responseSize, ok = metric.Data.(metricdata.Histogram[int64])
				require.True(t, ok)
			}
		}
	}
	require.Len(t, responseSize.DataPoints, 1)
	assert.Equal(t, int64(len("file contents")), responseSize.DataPoints[0].Sum)
}

func TestServeHTTPRecordsNoResponseSizeForHEAD(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	setupTestTracer(t)
	reader := setupTestMeter(t)

	req := httptest.NewRequest(http.MethodHead, "http://example.com/path", nil)
	ctx := hooktest.NewMockHookContext()
	BeforeServeHTTP(ctx, nil, httptest.NewRecorder(), req)
	w, ok := ctx.GetParam(responseWriterIndex).(http.ResponseWriter)
	require.True(t, ok)
	// net/http accepts and discards body writes for HEAD requests.
	_, err := w.Write([]byte("response"))
	require.NoError(t, err)
	AfterServeHTTP(ctx)

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	var names []string
	for _, scope := range got.ScopeMetrics {
		for _, metric := range scope.Metrics {
			names = append(names, metric.Name)
		}
	}
	assert.Contains(t, names, "http.server.request.duration")
	assert.NotContains(t, names, "http.server.response.body.size")
}

func TestBeforeServeHTTP(t *testing.T) {
	tests := []struct {
		name            string
		setupEnv        func(t *testing.T)
		setupRequest    func() *http.Request
		expectSpan      bool
		validateSpan    func(*testing.T, trace.Span)
		validateWriter  func(*testing.T, http.ResponseWriter)
		validateContext func(*testing.T, *http.Request)
	}{
		{
			name: "basic request creates span",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupRequest: func() *http.Request {
				return httptest.NewRequest("GET", "http://example.com/path", nil)
			},
			expectSpan: true,
			validateSpan: func(t *testing.T, span trace.Span) {
				assert.NotNil(t, span)
			},
			validateWriter: func(t *testing.T, w http.ResponseWriter) {
				_, ok := w.(*writerWrapper)
				assert.True(t, ok, "writer should be wrapped")
			},
		},
		{
			name: "instrumentation disabled",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupRequest: func() *http.Request {
				return httptest.NewRequest("GET", "http://example.com/path", nil)
			},
			expectSpan: false,
		},
		{
			name: "POST request",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupRequest: func() *http.Request {
				return httptest.NewRequest("POST", "http://example.com/api/data", nil)
			},
			expectSpan: true,
		},
		{
			name: "request with trace context propagation",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupRequest: func() *http.Request {
				req := httptest.NewRequest("GET", "http://example.com/path", nil)
				// Add traceparent header to simulate incoming trace
				req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0bb902b7-01")
				return req
			},
			expectSpan: true,
			validateContext: func(t *testing.T, req *http.Request) {
				// Context should have extracted trace
				spanCtx := trace.SpanContextFromContext(req.Context())
				assert.True(t, spanCtx.IsValid())
			},
		},
		{
			name: "request with route pattern (Go 1.22+)",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupRequest: func() *http.Request {
				req := httptest.NewRequest("GET", "http://example.com/users/123", nil)
				req.SetPathValue("id", "123")
				return req
			},
			expectSpan: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset initialization for each test by creating a new once
			initOnce = *new(sync.Once)

			tt.setupEnv(t)
			sr, _ := setupTestTracer(t)

			req := tt.setupRequest()
			w := httptest.NewRecorder()
			mockCtx := hooktest.NewMockHookContext()

			BeforeServeHTTP(mockCtx, nil, w, req)

			if tt.expectSpan {
				spans := sr.Ended()
				// Span should not be ended yet in Before hook
				assert.Equal(t, 0, len(spans), "span should not be ended in Before hook")

				// Check that data was stored
				data, ok := mockCtx.GetData().(*hookData)
				require.True(t, ok, "data should be stored")
				require.NotNil(t, data, "data should not be nil")

				span := data.span
				require.NotNil(t, span, "span should not be nil")

				if tt.validateSpan != nil {
					tt.validateSpan(t, span)
				}

				// Check that ResponseWriter was wrapped
				wrappedWriter, ok := mockCtx.GetParam(1).(http.ResponseWriter)
				require.True(t, ok, "param 1 should be ResponseWriter")
				require.NotNil(t, wrappedWriter, "wrapped writer should not be nil")

				if tt.validateWriter != nil {
					tt.validateWriter(t, wrappedWriter)
				}

				if tt.validateContext != nil {
					// Get the updated request with the new context
					updatedReq, ok := mockCtx.GetParam(2).(*http.Request)
					require.True(t, ok, "param 2 should be updated request")
					tt.validateContext(t, updatedReq)
				}
			} else {
				// No span should be created
				data := mockCtx.GetData()
				assert.Nil(t, data, "no data should be stored when instrumentation disabled")
			}
		})
	}
}

func TestAfterServeHTTP(t *testing.T) {
	tests := []struct {
		name         string
		setupEnv     func(t *testing.T)
		setupContext func(*testing.T, *sdktrace.TracerProvider) hook.HookContext
		statusCode   int
		validateSpan func(*testing.T, []sdktrace.ReadOnlySpan)
	}{
		{
			name: "successful 200 response",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /path",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				mockCtx := hooktest.NewMockHookContext()
				wrapper := &writerWrapper{
					ResponseWriter: httptest.NewRecorder(),
					statusCode:     200,
				}
				mockCtx.SetParam(1, wrapper)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				span := spans[0]
				assert.Equal(t, codes.Unset, span.Status().Code)
			},
		},
		{
			name: "404 not found",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /notfound",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				mockCtx := hooktest.NewMockHookContext()
				wrapper := &writerWrapper{
					ResponseWriter: httptest.NewRecorder(),
					statusCode:     404,
				}
				mockCtx.SetParam(1, wrapper)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 404,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				span := spans[0]
				// 404 is not an error from OTel perspective for servers
				assert.Equal(t, codes.Unset, span.Status().Code)
			},
		},
		{
			name: "500 internal server error",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /error",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				mockCtx := hooktest.NewMockHookContext()
				wrapper := &writerWrapper{
					ResponseWriter: httptest.NewRecorder(),
					statusCode:     500,
				}
				mockCtx.SetParam(1, wrapper)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 500,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				span := spans[0]
				assert.Equal(t, codes.Error, span.Status().Code)
			},
		},
		{
			name: "no data in context",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(_ *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				return hooktest.NewMockHookContext()
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				// No span should be ended
				assert.Equal(t, 0, len(spans))
			},
		},
		{
			name: "instrumentation disabled",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /path",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				mockCtx := hooktest.NewMockHookContext()
				wrapper := &writerWrapper{
					ResponseWriter: httptest.NewRecorder(),
					statusCode:     200,
				}
				mockCtx.SetParam(1, wrapper)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				// The span should still be ended when instrumentation is disabled.
				assert.Equal(t, 1, len(spans))
			},
		},
		{
			name: "no wrapper in context",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /path",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				mockCtx := hooktest.NewMockHookContext()
				// Don't set param 1, defaults to 200
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				// Should still work with default 200
				span := spans[0]
				assert.Equal(t, codes.Unset, span.Status().Code)
			},
		},
		{
			name: "matched route renames span and sets http.route",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				req := httptest.NewRequest("GET", "http://example.com/hello/world", nil)
				req.Pattern = "GET /hello/{name}"

				mockCtx := hooktest.NewMockHookContext()
				mockCtx.SetParam(1, &writerWrapper{ResponseWriter: httptest.NewRecorder(), statusCode: 200})
				mockCtx.SetParam(2, req)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				span := spans[0]
				assert.Equal(t, "GET /hello/{name}", span.Name())
				assert.Contains(t, span.Attributes(), semconv.HTTPRoute("/hello/{name}"))
			},
		},
		{
			// gin and chi name the span themselves and leave r.Pattern empty.
			name: "unmatched route leaves span name alone",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			setupContext: func(t *testing.T, tp *sdktrace.TracerProvider) hook.HookContext {
				testTracer := tp.Tracer(instrumentationName)
				_, span := testTracer.Start(
					t.Context(),
					"GET /set/by/gin",
					trace.WithSpanKind(trace.SpanKindServer),
				)

				req := httptest.NewRequest("GET", "http://example.com/hello/world", nil)

				mockCtx := hooktest.NewMockHookContext()
				mockCtx.SetParam(1, &writerWrapper{ResponseWriter: httptest.NewRecorder(), statusCode: 200})
				mockCtx.SetParam(2, req)
				mockCtx.SetData(&hookData{span: span})
				return mockCtx
			},
			statusCode: 200,
			validateSpan: func(t *testing.T, spans []sdktrace.ReadOnlySpan) {
				require.Len(t, spans, 1)
				span := spans[0]
				assert.Equal(t, "GET /set/by/gin", span.Name())
				for _, attr := range span.Attributes() {
					assert.NotEqual(t, semconv.HTTPRouteKey, attr.Key, "http.route must not be set")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Reset initialization for each test by creating a new once
			initOnce = *new(sync.Once)

			tt.setupEnv(t)
			sr, tp := setupTestTracer(t)

			mockCtx := tt.setupContext(t, tp)

			AfterServeHTTP(mockCtx)

			spans := sr.Ended()
			if tt.validateSpan != nil {
				tt.validateSpan(t, spans)
			}
		})
	}
}

func TestServerEnabler(t *testing.T) {
	tests := []struct {
		name     string
		setupEnv func(t *testing.T)
		expected bool
	}{
		{
			name: "enabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			expected: true,
		},
		{
			name: "disabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")
			},
			expected: false,
		},
		{
			name: "not in enabled list",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "grpc")
			},
			expected: false,
		},
		{
			name: "default enabled when no env set",
			setupEnv: func(t *testing.T) {
				// No environment variables set - should be enabled by default
			},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupEnv(t)

			enabler := netHttpServerEnabler{}
			result := enabler.Enable()
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestWriterWrapper_IntegrationWithHandler(t *testing.T) {
	tests := []struct {
		name               string
		handler            http.HandlerFunc
		expectedStatusCode int
		expectedBody       string
	}{
		{
			name: "handler that sets status",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte("created"))
			},
			expectedStatusCode: http.StatusCreated,
			expectedBody:       "created",
		},
		{
			name: "handler that only writes",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Write([]byte("ok"))
			},
			expectedStatusCode: http.StatusOK,
			expectedBody:       "ok",
		},
		{
			name: "handler that returns error",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Error(w, "internal error", http.StatusInternalServerError)
			},
			expectedStatusCode: http.StatusInternalServerError,
			expectedBody:       "internal error\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			wrapper := &writerWrapper{
				ResponseWriter: rec,
				statusCode:     http.StatusOK,
			}

			req := httptest.NewRequest("GET", "/test", nil)
			tt.handler(wrapper, req)

			assert.Equal(t, tt.expectedStatusCode, wrapper.statusCode)
			assert.Equal(t, tt.expectedBody, rec.Body.String())
		})
	}
}

func TestAfterServeHTTP_DisabledAfterStart_Regression(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")

	initOnce = *new(sync.Once)
	sr, _ := setupTestTracer(t)

	req := httptest.NewRequest("GET", "/test", nil)
	w := httptest.NewRecorder()
	mockCtx := hooktest.NewMockHookContext()

	BeforeServeHTTP(mockCtx, nil, w, req)

	ended := sr.Ended()
	assert.Empty(t, ended, "span should not be ended before AfterServeHTTP")

	// Disable instrumentation while the request is in flight.
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")

	AfterServeHTTP(mockCtx)

	ended = sr.Ended()
	require.Len(t, ended, 1, "[] should have 1 item(s), but has 0")
	assert.Equal(t, "GET", ended[0].Name())
}

// BenchmarkServeHTTPHooks measures the per-request overhead of the hook pair.
// Run with -benchmem to see the allocation count.
func BenchmarkServeHTTPHooks(b *testing.B) {
	b.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = *new(sync.Once)
	tp := sdktrace.NewTracerProvider()
	otel.SetTracerProvider(tp)
	b.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	req := httptest.NewRequest("GET", "http://example.com/path", nil)
	w := httptest.NewRecorder()

	b.ReportAllocs()
	for b.Loop() {
		mockCtx := hooktest.NewMockHookContext()
		BeforeServeHTTP(mockCtx, nil, w, req)
		AfterServeHTTP(mockCtx)
	}
}

func TestServeHTTPMetricsIgnoreRequestHost(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	setupTestTracer(t)
	reader := setupTestMeter(t)

	for _, host := range []string{"a.example.com:8081", "b.example.com:8082", "c.example.com"} {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/path", nil)
		ctx := hooktest.NewMockHookContext()
		BeforeServeHTTP(ctx, nil, httptest.NewRecorder(), req)
		AfterServeHTTP(ctx)
	}

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	var duration metricdata.Histogram[float64]
	for _, scope := range got.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == "http.server.request.duration" {
				var ok bool
				duration, ok = metric.Data.(metricdata.Histogram[float64])
				require.True(t, ok)
			}
		}
	}

	require.Len(t, duration.DataPoints, 1, "requests that differ only in Host must share one series")
	attrs := duration.DataPoints[0].Attributes
	_, hasAddress := attrs.Value("server.address")
	_, hasPort := attrs.Value("server.port")
	assert.False(t, hasAddress)
	assert.False(t, hasPort)
	assert.Equal(t, uint64(3), duration.DataPoints[0].Count)
}

func TestServeHTTPSkipsOTELExporterRequests(t *testing.T) {
	exporterUserAgents := []string{
		"OTel OTLP Exporter Go/1.47.0",
		"OTel Go OTLP over HTTP/protobuf metrics exporter/1.47.0",
		"OTel Go OTLP over HTTP/protobuf logs exporter/0.20.0",
		"OTel-Go-OTLP/1.0",
	}

	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	oldLogger := logger
	t.Cleanup(func() { logger = oldLogger })
	var logBuf bytes.Buffer
	logger = slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	for _, userAgent := range exporterUserAgents {
		req := httptest.NewRequest(http.MethodPost, "http://localhost:4318/v1/traces", nil)
		req.Header.Set("User-Agent", userAgent)
		mockCtx := hooktest.NewMockHookContext()

		BeforeServeHTTP(mockCtx, nil, httptest.NewRecorder(), req)
		assert.Nil(t, mockCtx.GetData(), "exporter request %q must not store hookData", userAgent)
		assert.Contains(t, logBuf.String(), userAgent)
		AfterServeHTTP(mockCtx)
	}
	assert.Contains(t, logBuf.String(), `"msg":"Skipping OTel exporter request"`)

	// Nil request must also return without panicking or emitting spans.
	nilCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(nilCtx, nil, httptest.NewRecorder(), nil)
	AfterServeHTTP(nilCtx)

	assert.Empty(t, sr.Ended(), "OTel exporter requests must not record server spans")

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	assert.Empty(t, got.ScopeMetrics, "OTel exporter requests must not record HTTP server metrics")

	// Normal client traffic on the same server still produces a span.
	normalReq := httptest.NewRequest(http.MethodGet, "http://localhost:4318/health", nil)
	normalReq.Header.Set("User-Agent", "Go-http-client/1.1")
	normalCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(normalCtx, nil, httptest.NewRecorder(), normalReq)
	AfterServeHTTP(normalCtx)
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, len(exporterUserAgents), strings.Count(logBuf.String(), `"msg":"Skipping OTel exporter request"`))
}

func collectDurationRoute(t *testing.T, reader *sdkmetric.ManualReader) (string, bool) {
	t.Helper()
	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &got))
	for _, scope := range got.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			hist, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			require.Len(t, hist.DataPoints, 1)
			val, exists := hist.DataPoints[0].Attributes.Value(semconv.HTTPRouteKey)
			if !exists {
				return "", false
			}
			return val.AsString(), true
		}
	}
	t.Fatal("http.server.request.duration metric not recorded")
	return "", false
}

func TestServeHTTP_NestedServeMuxPreservesInnerRoute(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	outerReq := httptest.NewRequest(http.MethodGet, "http://example.com/mw/orders/9", nil)
	serverCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(serverCtx, nil, httptest.NewRecorder(), outerReq)

	// Simulate an outer ServeMux matching "/mw/" and middleware copying the
	// request with r.WithContext before dispatching to an inner ServeMux.
	serverReq, ok := serverCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	outerMuxCtx := hooktest.NewMockHookContext(nil, nil, serverReq)
	BeforeMuxServeHTTP(outerMuxCtx, nil, nil, serverReq)
	serverReq.Pattern = "/mw/"

	type ctxKey struct{}
	innerReq := serverReq.WithContext(context.WithValue(serverReq.Context(), ctxKey{}, "req-id"))
	innerMuxCtx := hooktest.NewMockHookContext(nil, nil, innerReq)
	BeforeMuxServeHTTP(innerMuxCtx, nil, nil, innerReq)
	innerReq.Pattern = "GET /mw/orders/{id}"

	// Inner ServeMux unwinds before outer ServeMux.
	AfterMuxServeHTTP(innerMuxCtx)
	AfterMuxServeHTTP(outerMuxCtx)
	AfterServeHTTP(serverCtx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /mw/orders/{id}", ended[0].Name())

	var gotRoute string
	for _, a := range ended[0].Attributes() {
		if a.Key == semconv.HTTPRouteKey {
			gotRoute = a.Value.AsString()
		}
	}
	assert.Equal(t, "/mw/orders/{id}", gotRoute)

	metricRoute, hasMetricRoute := collectDurationRoute(t, reader)
	require.True(t, hasMetricRoute)
	assert.Equal(t, "/mw/orders/{id}", metricRoute)
}

func TestServeHTTP_StripPrefixPreservesInnerRoute(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	outerReq := httptest.NewRequest(http.MethodGet, "http://example.com/v2/items/3", nil)
	serverCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(serverCtx, nil, httptest.NewRecorder(), outerReq)

	serverReq, ok := serverCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	outerMuxCtx := hooktest.NewMockHookContext(nil, nil, serverReq)
	BeforeMuxServeHTTP(outerMuxCtx, nil, nil, serverReq)
	serverReq.Pattern = "/v2/"

	// http.StripPrefix copies the request and strips the prefix before inner ServeMux.
	innerReq := serverReq.Clone(serverReq.Context())
	innerReq.URL.Path = "/items/3"
	innerMuxCtx := hooktest.NewMockHookContext(nil, nil, innerReq)
	BeforeMuxServeHTTP(innerMuxCtx, nil, nil, innerReq)
	innerReq.Pattern = "GET /items/{id}"

	AfterMuxServeHTTP(innerMuxCtx)
	AfterMuxServeHTTP(outerMuxCtx)
	AfterServeHTTP(serverCtx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /items/{id}", ended[0].Name())

	metricRoute, hasMetricRoute := collectDurationRoute(t, reader)
	require.True(t, hasMetricRoute)
	assert.Equal(t, "/items/{id}", metricRoute)
}

func TestServeHTTP_InnerUnmatchedFallsBackToOuterRoute(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	outerReq := httptest.NewRequest(http.MethodGet, "http://example.com/mw/missing", nil)
	serverCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(serverCtx, nil, httptest.NewRecorder(), outerReq)

	serverReq, ok := serverCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	outerMuxCtx := hooktest.NewMockHookContext(nil, nil, serverReq)
	BeforeMuxServeHTTP(outerMuxCtx, nil, nil, serverReq)
	serverReq.Pattern = "/mw/"

	innerReq := serverReq.Clone(serverReq.Context())
	innerMuxCtx := hooktest.NewMockHookContext(nil, nil, innerReq)
	BeforeMuxServeHTTP(innerMuxCtx, nil, nil, innerReq)
	innerReq.Pattern = "" // unmatched 404 in inner mux

	AfterMuxServeHTTP(innerMuxCtx)
	AfterMuxServeHTTP(outerMuxCtx)
	AfterServeHTTP(serverCtx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /mw/", ended[0].Name())

	metricRoute, hasMetricRoute := collectDurationRoute(t, reader)
	require.True(t, hasMetricRoute)
	assert.Equal(t, "/mw/", metricRoute)
}

func TestServeHTTP_FrameworkRouteNotOverwrittenByOuterServeMux(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	outerReq := httptest.NewRequest(http.MethodGet, "http://example.com/g/users/5", nil)
	serverCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(serverCtx, nil, httptest.NewRecorder(), outerReq)

	serverReq, ok := serverCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	outerMuxCtx := hooktest.NewMockHookContext(nil, nil, serverReq)
	BeforeMuxServeHTTP(outerMuxCtx, nil, nil, serverReq)
	serverReq.Pattern = "/g/"

	// Simulate an inner framework router (e.g. Gin, Echo, Chi, Mux) resolving its route.
	httpsemconv.EnterServerRoute(serverReq.Context())
	httpsemconv.SetServerRoute(serverReq.Context(), "/g/users/:id")
	httpsemconv.LeaveServerRoute(serverReq.Context())

	// Outer ServeMux finishes afterwards and must not overwrite the framework route.
	AfterMuxServeHTTP(outerMuxCtx)
	AfterServeHTTP(serverCtx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /g/users/:id", ended[0].Name())

	var gotRoute string
	for _, a := range ended[0].Attributes() {
		if a.Key == semconv.HTTPRouteKey {
			gotRoute = a.Value.AsString()
		}
	}
	assert.Equal(t, "/g/users/:id", gotRoute)

	metricRoute, hasMetricRoute := collectDurationRoute(t, reader)
	require.True(t, hasMetricRoute)
	assert.Equal(t, "/g/users/:id", metricRoute)
}

func TestServeHTTP_OuterFrameworkPreRouteOverriddenByInnerServeMux(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	outerReq := httptest.NewRequest(http.MethodGet, "http://example.com/proxy/orders/9", nil)
	serverCtx := hooktest.NewMockHookContext()
	BeforeServeHTTP(serverCtx, nil, httptest.NewRecorder(), outerReq)

	serverReq, ok := serverCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)

	// Simulate an outer framework (e.g. Gin, Echo, Gorilla Mux) recording its
	// wildcard route before dispatching to its child handler.
	httpsemconv.EnterServerRoute(serverReq.Context())
	httpsemconv.SetServerRoute(serverReq.Context(), "/proxy/*path")

	// Child handler dispatches to an inner ServeMux, which resolves a deeper route.
	innerReq := serverReq.Clone(serverReq.Context())
	innerMuxCtx := hooktest.NewMockHookContext(nil, nil, innerReq)
	BeforeMuxServeHTTP(innerMuxCtx, nil, nil, innerReq)
	innerReq.Pattern = "GET /proxy/orders/{id}"
	AfterMuxServeHTTP(innerMuxCtx)

	httpsemconv.LeaveServerRoute(serverReq.Context())
	AfterServeHTTP(serverCtx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /proxy/orders/{id}", ended[0].Name())

	var gotRoute string
	for _, a := range ended[0].Attributes() {
		if a.Key == semconv.HTTPRouteKey {
			gotRoute = a.Value.AsString()
		}
	}
	assert.Equal(t, "/proxy/orders/{id}", gotRoute)

	metricRoute, hasMetricRoute := collectDurationRoute(t, reader)
	require.True(t, hasMetricRoute)
	assert.Equal(t, "/proxy/orders/{id}", metricRoute)
}

func TestAfterMuxServeHTTP_DisabledAndNilSafe(t *testing.T) {
	assert.NotPanics(t, func() {
		BeforeMuxServeHTTP(nil, nil, nil, nil)
		BeforeMuxServeHTTP(hooktest.NewMockHookContext(), nil, nil, nil)
		AfterMuxServeHTTP(nil)
		AfterMuxServeHTTP(hooktest.NewMockHookContext())
	})

	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")
	req := httptest.NewRequest(http.MethodGet, "http://example.com/x", nil)
	req = req.WithContext(httpsemconv.WithServerRoute(req.Context()))
	req.Pattern = "GET /x"

	muxCtx := hooktest.NewMockHookContext(nil, nil, req)
	BeforeMuxServeHTTP(muxCtx, nil, nil, req)
	AfterMuxServeHTTP(muxCtx)
	_, resolved := httpsemconv.ServerRoute(req.Context())
	assert.False(t, resolved)
}

func TestBeforeServerServeHTTP_RecordsSpanAndMetrics(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	reader := setupTestMeter(t)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/items", nil)
	req.Pattern = "GET /items"
	ctx := hooktest.NewMockHookContext()
	srv := &http.Server{}
	BeforeServerServeHTTP(ctx, srv, httptest.NewRecorder(), req, false, http.NotFoundHandler())

	w, ok := ctx.GetParam(responseWriterIndex).(http.ResponseWriter)
	require.True(t, ok)
	wrappedReq, ok := ctx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok)
	assert.True(t, trace.SpanContextFromContext(wrappedReq.Context()).IsValid())

	w.WriteHeader(http.StatusAccepted)
	_, err := w.Write([]byte("ok"))
	require.NoError(t, err)
	AfterServeHTTP(ctx)

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "GET /items", ended[0].Name())
	assert.Equal(t, trace.SpanKindServer, ended[0].SpanKind())

	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &got))
	var durationCount uint64
	for _, scope := range got.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == "http.server.request.duration" {
				if hist, histOK := m.Data.(metricdata.Histogram[float64]); histOK && len(hist.DataPoints) == 1 {
					durationCount = hist.DataPoints[0].Count
				}
			}
		}
	}
	assert.Equal(t, uint64(1), durationCount)
}

// recoverPanicValue runs fn and returns the value it panicked with, or nil if
// it returned normally.
func recoverPanicValue(fn func()) any {
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		fn()
	}()
	return recovered
}

func collectDurationDataPoint(t *testing.T, reader *sdkmetric.ManualReader) metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var got metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &got))
	for _, scope := range got.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			hist, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok)
			require.Len(t, hist.DataPoints, 1)
			return hist.DataPoints[0]
		}
	}
	t.Fatal("http.server.request.duration metric not recorded")
	return metricdata.HistogramDataPoint[float64]{}
}

func TestHandlerPanicked(t *testing.T) {
	assert.False(t, handlerPanicked(), "no panic is active on a normal call")

	var detected bool
	recovered := recoverPanicValue(func() {
		defer func() { detected = handlerPanicked() }()
		panic("boom")
	})
	assert.Equal(t, "boom", recovered, "panic must propagate unchanged")
	assert.True(t, detected, "unwinding panic must be detected")
}

func TestAfterServeHTTPHandlerPanic(t *testing.T) {
	tests := []struct {
		name           string
		writeStatus    int
		writeBody      bool
		wantStatusAttr bool
		wantStatusCode int64
	}{
		{
			name:           "before any response is written",
			writeStatus:    0,
			wantStatusAttr: false,
		},
		{
			name:           "after headers were written",
			writeStatus:    http.StatusCreated,
			writeBody:      true,
			wantStatusAttr: true,
			wantStatusCode: http.StatusCreated,
		},
		{
			name:           "after a 500 was written",
			writeStatus:    http.StatusInternalServerError,
			writeBody:      true,
			wantStatusAttr: true,
			wantStatusCode: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			initOnce = sync.Once{}
			sr, _ := setupTestTracer(t)
			reader := setupTestMeter(t)

			req := httptest.NewRequest(http.MethodGet, "http://example.com/panic", nil)
			ctx := hooktest.NewMockHookContext()
			BeforeServeHTTP(ctx, nil, httptest.NewRecorder(), req)

			if tt.writeStatus != 0 {
				w, ok := ctx.GetParam(responseWriterIndex).(http.ResponseWriter)
				require.True(t, ok)
				w.WriteHeader(tt.writeStatus)
				if tt.writeBody {
					_, err := w.Write([]byte("partial"))
					require.NoError(t, err)
				}
			}

			recovered := recoverPanicValue(func() {
				defer AfterServeHTTP(ctx)
				panic("handler panic")
			})
			require.Equal(t, "handler panic", recovered, "handler panic must propagate")

			ended := sr.Ended()
			require.Len(t, ended, 1)
			span := ended[0]
			assert.Equal(t, codes.Error, span.Status().Code)
			assert.Equal(t, "handler panic", span.Status().Description)

			var gotErrorType string
			var gotStatus any
			hasStatus := false
			for _, attr := range span.Attributes() {
				switch attr.Key {
				case semconv.ErrorTypeKey:
					gotErrorType = attr.Value.AsString()
				case semconv.HTTPResponseStatusCodeKey:
					hasStatus = true
					gotStatus = attr.Value.AsInt64()
				}
			}
			assert.Equal(t, "panic", gotErrorType)
			if tt.wantStatusAttr {
				assert.True(t, hasStatus, "http.response.status_code must be set once headers were written")
				assert.Equal(t, tt.wantStatusCode, gotStatus)
			} else {
				assert.False(t, hasStatus, "http.response.status_code must be omitted when no response was written")
			}

			dp := collectDurationDataPoint(t, reader)
			assert.Equal(t, uint64(1), dp.Count)
			metricErrorType, ok := dp.Attributes.Value(semconv.ErrorTypeKey)
			require.True(t, ok, "http.server.request.duration must carry error.type")
			assert.Equal(t, "panic", metricErrorType.AsString())

			metricStatus, ok := dp.Attributes.Value(semconv.HTTPResponseStatusCodeKey)
			if tt.wantStatusAttr {
				require.True(t, ok, "http.server.request.duration must carry http.response.status_code")
				assert.Equal(t, tt.wantStatusCode, metricStatus.AsInt64())
			} else {
				assert.False(t, ok, "http.server.request.duration must omit http.response.status_code")
			}
		})
	}
}
