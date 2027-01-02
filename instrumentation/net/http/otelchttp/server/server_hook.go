// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp"
	instrumentationKey  = "nethttp"
	responseWriterIndex = 1
	requestIndex        = 2
)

var (
	logger     = runtime.Logger()
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	metrics    httpsemconv.HTTPServer //nolint:gochecknoglobals // set once by initInstrumentation, like tracer and propagator
	initOnce   sync.Once
)

func initInstrumentation() {
	initOnce.Do(func() {
		version := runtime.ModuleVersion()
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(version),
		)
		propagator = otel.GetTextMapPropagator()
		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(version),
			metric.WithSchemaURL(otelsemconv.SchemaURL),
		)
		metrics = httpsemconv.NewHTTPServer(meter)
		logger.Info("HTTP server instrumentation initialized")
	})
}

// debugEnabled gates per-request Debug calls: slog evaluates arguments before
// checking the level, so an unguarded call pays for r.URL.String() and
// attribute boxing on every request even when debug logging is off.
func debugEnabled() bool {
	return logger.Enabled(context.Background(), slog.LevelDebug)
}

// netHttpServerEnabler controls whether server instrumentation is enabled
type netHttpServerEnabler struct{}

func (n netHttpServerEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var serverEnabler = netHttpServerEnabler{}

// hookData carries span state from BeforeServeHTTP to AfterServeHTTP. A typed
// struct instead of SetKeyData's map[string]interface{} keeps the per-request
// cost to a single small allocation with no map or string hashing.
type hookData struct {
	ctx               context.Context
	req               *http.Request
	span              trace.Span
	start             time.Time
	activeMetricAttrs attribute.Set
}

func BeforeServeHTTP(ictx hook.HookContext, recv interface{}, w http.ResponseWriter, r *http.Request) {
	if !runtime.Ready() {
		return
	}
	// This runs once per request; keep the disabled path free of logging.
	if !serverEnabler.Enable() || r == nil {
		return
	}

	// Skip OTel exporter requests so an instrumented OTLP/HTTP receiver does
	// not trace its own exports in a loop.
	if httpsemconv.IsOTELExporterRequest(r) {
		if l := logger; l.Enabled(r.Context(), slog.LevelDebug) {
			l.DebugContext(
				r.Context(),
				"Skipping OTel exporter request",
				"user_agent",
				r.Header.Get("User-Agent"),
			)
		}
		return
	}

	initInstrumentation()

	if debugEnabled() {
		logger.Debug("BeforeServeHTTP called",
			"method", r.Method,
			"url", r.URL.String(),
			"remote_addr", r.RemoteAddr)
	}

	// Incoming headers are the only trace parent a server boundary may use;
	// net/http connection goroutines spawned by Serve inherit any GLS span open
	// when the server started. Keep any explicit context span intact while
	// blocking GLS fallback.
	parent := runtime.WithoutGLSFallback(r.Context())

	// Extract trace context from incoming request headers
	ctx := propagator.Extract(parent, propagation.HeaderCarrier(r.Header))
	ctx = httpsemconv.WithServerRoute(ctx)

	// Get trace attributes from semconv
	attrs := httpsemconv.HTTPServerRequestTraceAttrs("", r)

	// Route isn't known until ServeMux matches. AfterServeHTTP renames the span.
	spanName := httpsemconv.HTTPServerSpanName(r.Method, "")

	// Start span
	ctx, span := tracer.Start(ctx,
		spanName,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...),
	)

	// Wrap ResponseWriter to capture status code
	wrapper := &writerWrapper{
		ResponseWriter: w,
		statusCode:     http.StatusOK,
	}
	ictx.SetParam(responseWriterIndex, wrapper)

	// Update request with new context containing the span
	newReq := r.WithContext(ctx)
	ictx.SetParam(requestIndex, newReq)

	activeMetricAttrs := attribute.NewSet(metrics.ActiveRequestMetricAttributes("", r, nil)...)
	metrics.AddActiveRequests(ctx, 1, activeMetricAttrs)

	// Store data for after hook
	ictx.SetData(&hookData{
		ctx:               ctx,
		req:               r,
		span:              span,
		start:             time.Now(),
		activeMetricAttrs: activeMetricAttrs,
	})
}

// BeforeServerServeHTTP adapts Go 1.28+'s (*http.Server).serveHTTP signature to
// BeforeServeHTTP. Parameter slots 1 and 2 remain ResponseWriter and *Request so
// AfterServeHTTP works identically across Go <1.28 and Go 1.28+.
func BeforeServerServeHTTP( //nolint:revive // argument-limit: matches (*http.Server).serveHTTP (HookContext + recv + 4 params)
	ictx hook.HookContext,
	recv *http.Server,
	w http.ResponseWriter,
	r *http.Request,
	_ bool,
	_ http.Handler,
) {
	BeforeServeHTTP(ictx, recv, w, r)
}

func AfterServeHTTP(ictx hook.HookContext) {
	data, ok := ictx.GetData().(*hookData)
	if !ok || data == nil || data.span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("AfterServeHTTP: no span from before hook")
		return
	}
	initInstrumentation()

	ctx := data.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	defer metrics.AddActiveRequests(ctx, -1, data.activeMetricAttrs)

	span := data.span
	defer span.End()

	// Inner routers (nested ServeMux, Gin, Echo, Chi, Mux) resolve their
	// route before any enclosing ServeMux finishes and record it on the
	// context's route holder, which survives r.WithContext / http.StripPrefix
	// request copies. Fall back to r.Pattern when no route holder resolved one.
	r, _ := ictx.GetParam(requestIndex).(*http.Request)
	route, resolved := httpsemconv.ServerRoute(ctx)
	if !resolved && r != nil {
		route = httpsemconv.HTTPRoute(r.Pattern)
	}
	if route != "" && span.IsRecording() {
		method := ""
		if r != nil {
			method = r.Method
		} else if data.req != nil {
			method = data.req.Method
		}
		span.SetName(httpsemconv.HTTPServerSpanName(method, route))
		span.SetAttributes(httpsemconv.HTTPServerRoute(route))
	}

	// Extract status code from wrapped ResponseWriter
	statusCode := http.StatusOK
	responseSize := int64(0)
	if p, ok := ictx.GetParam(responseWriterIndex).(http.ResponseWriter); ok {
		if wrapper, ok := p.(*writerWrapper); ok {
			statusCode = wrapper.statusCode
			// net/http discards body writes for HEAD requests, so none reach the client.
			if data.req == nil || data.req.Method != http.MethodHead {
				responseSize = wrapper.written
			}
		}
	}

	// Add response attributes
	attrs := httpsemconv.HTTPServerResponseTraceAttrs(statusCode, responseSize)
	span.SetAttributes(attrs...)

	// Set span status based on status code
	code, desc := httpsemconv.HTTPServerStatus(statusCode)
	if code != codes.Unset {
		span.SetStatus(code, desc)
	}

	if req := data.req; req != nil {
		metricAttrs := []attribute.KeyValue(nil)
		if statusCode >= 500 && statusCode < 600 {
			metricAttrs = append(metricAttrs, otelsemconv.ErrorTypeKey.String(strconv.Itoa(statusCode)))
		}
		metrics.RecordMetrics(
			ctx,
			"",
			req,
			statusCode,
			route,
			req.ContentLength,
			responseSize,
			time.Since(data.start).Seconds(),
			metricAttrs,
		)
	}

	if debugEnabled() {
		logger.Debug("AfterServeHTTP called",
			"status_code", statusCode,
			"duration_ms", time.Since(data.start).Milliseconds())
	}
}

// BeforeMuxServeHTTP runs before (*http.ServeMux).ServeHTTP and enters a
// routing scope on the request context so deeper nested routers take
// precedence over enclosing ones.
func BeforeMuxServeHTTP(ictx hook.HookContext, _ *http.ServeMux, _ http.ResponseWriter, r *http.Request) {
	if !runtime.Ready() || !serverEnabler.Enable() || ictx == nil || r == nil {
		return
	}
	ictx.SetData(r)
	httpsemconv.EnterServerRoute(r.Context())
}

// AfterMuxServeHTTP runs after (*http.ServeMux).ServeHTTP returns. Because
// nested ServeMux handlers unwind from inner to outer, recording the matched
// pattern at the active nesting depth ensures the deepest matched pattern
// wins and survives request copies made by middleware such as
// http.StripPrefix or r.WithContext.
func AfterMuxServeHTTP(ictx hook.HookContext) {
	if !runtime.Ready() || ictx == nil {
		return
	}
	if req, ok := ictx.GetData().(*http.Request); ok && req != nil {
		defer httpsemconv.LeaveServerRoute(req.Context())
	}
	if !serverEnabler.Enable() {
		return
	}
	r, ok := ictx.GetParam(requestIndex).(*http.Request)
	if !ok || r == nil {
		return
	}
	if route := httpsemconv.HTTPRoute(r.Pattern); route != "" {
		httpsemconv.SetServerRoute(r.Context(), route)
	}
}
