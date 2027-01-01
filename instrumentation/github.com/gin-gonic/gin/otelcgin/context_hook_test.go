// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// newGinContextWithRoute creates a *gin.Context that has FullPath() populated
// by routing a real request through a minimal gin engine. The returned context
// has the given span embedded in c.Request.Context().
func newGinContextWithRoute(t *testing.T, method, routePattern, url string, span trace.Span) *gin.Context {
	t.Helper()

	var captured *gin.Context
	r := gin.New()
	r.Handle(method, routePattern, func(c *gin.Context) {
		captured = c
	})

	req := httptest.NewRequest(method, url, nil)
	if span != nil {
		ctx := trace.ContextWithSpan(t.Context(), span)
		req = req.WithContext(ctx)
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.NotNil(t, captured, "no handler was invoked; check route pattern and URL")
	return captured
}

func setupContextTracer(t *testing.T) (*tracetest.SpanRecorder, trace.Tracer) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return sr, tp.Tracer("test")
}

func TestBeforeNext_UpdatesSpanNameAndRoute(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, "GET /users/:id", ended.Name(), "span name should include route pattern")

	attrs := make(map[string]interface{})
	for _, a := range ended.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	assert.Equal(t, "/users/:id", attrs["http.route"], "http.route attribute should be the pattern, not the URL")
}

func TestBeforeNext_EmptyRouteIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")

	// gin.CreateTestContext produces a context with no router match,
	// so FullPath() returns "". BeforeNext should be a no-op.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/does-not-exist", nil).
		WithContext(trace.ContextWithSpan(t.Context(), span))

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name(), "span name must not be modified when route is empty")
}

func TestBeforeNext_IdempotentOnMultipleNextCalls(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/items/:id", "/items/7", span)
	ictx := hooktest.NewMockHookContext(c)

	// Simulate multiple middleware calling c.Next().
	BeforeNext(ictx, c)
	BeforeNext(ictx, c)
	BeforeNext(ictx, c)

	span.End()
	require.Len(t, sr.Ended(), 1)

	// http.route should appear exactly once (not duplicated by repeated calls).
	var routeAttrCount int
	for _, a := range sr.Ended()[0].Attributes() {
		if string(a.Key) == "http.route" {
			routeAttrCount++
		}
	}
	assert.Equal(
		t,
		1,
		routeAttrCount,
		"http.route should be set exactly once regardless of how many times Next is called",
	)
}

func TestBeforeNext_NonRecordingSpanDoesNotBurnGate(t *testing.T) {
	sr, tr := setupContextTracer(t)

	// First call: request context has no span attached, so trace.SpanFromContext
	// returns a non-recording no-op span. The gate must NOT be set, because no
	// span update happened.
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", nil)
	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	// Second call: attach a recording span. Because the previous call did not
	// burn the gate, this call must still enrich the span.
	_, recording := tr.Start(t.Context(), "GET")
	c.Request = c.Request.WithContext(
		trace.ContextWithSpan(c.Request.Context(), recording),
	)
	BeforeNext(ictx, c)
	recording.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/:id", sr.Ended()[0].Name(),
		"recording span must be enriched even after a non-recording call ran first")

	attrs := make(map[string]interface{})
	for _, a := range sr.Ended()[0].Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	assert.Equal(t, "/users/:id", attrs["http.route"])
}

func TestBeforeNext_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "gin")

	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, "GET", ended.Name(),
		"span name must not be rewritten when gin instrumentation is disabled")

	attrs := make(map[string]any)
	for _, a := range ended.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	assert.NotContains(t, attrs, "http.route",
		"http.route must not be set when gin instrumentation is disabled")
}

func TestBeforeNext_NotInEnabledList(t *testing.T) {
	// An allow-list that covers the HTTP server instrumentation but not gin:
	// the server span is still produced, but gin must not enrich it.
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")

	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name(),
		"span name must not be rewritten when gin is absent from the enabled list")
}

func TestBeforeNext_InEnabledList(t *testing.T) {
	// Guards the opposite direction: the gate must not suppress enrichment
	// when gin is explicitly enabled.
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,gin")

	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/:id", sr.Ended()[0].Name(),
		"span name must be enriched when gin is in the enabled list")
}

func TestAfterNext_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "gin")

	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	_ = c.Error(errors.New("db connection lost"))

	AfterNext(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, codes.Unset, ended.Status().Code,
		"span status must not be set when gin instrumentation is disabled")
	assert.Empty(t, ended.Events(),
		"gin errors must not be recorded when gin instrumentation is disabled")
}

func TestAfterNext_UsesBeforeNextGateDecision(t *testing.T) {
	// gin is enabled when BeforeNext runs.
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	// The environment changes to disabled before Next returns. AfterNext must
	// still honor the decision BeforeNext made for this call, not re-read the
	// environment, or the depth counter and the enrichment it gates would
	// desync mid-request.
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "gin")

	_ = c.Error(errors.New("db connection lost"))
	AfterNext(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, "GET /users/:id", ended.Name(),
		"span name enriched by BeforeNext must stand even if gin is disabled before AfterNext runs")
	assert.Equal(t, codes.Error, ended.Status().Code,
		"AfterNext must record errors using BeforeNext's gate decision, not a fresh environment read")
}

func TestAfterNext_RecordsGinErrors(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)

	_ = c.Error(errors.New("db connection lost"))
	_ = c.Error(errors.New("fallback failed"))

	AfterNext(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Contains(t, ended.Status().Description, "db connection lost")
	assert.Contains(t, ended.Status().Description, "fallback failed")

	events := ended.Events()
	require.Len(t, events, 2)
	assert.Equal(t, "exception", events[0].Name)
	assert.Equal(t, "exception", events[1].Name)
	assert.Contains(t, ended.Attributes(), semconv.ErrorType(errors.New("")),
		"error.type must be set from the last error")
}

type fallbackError struct{}

func (fallbackError) Error() string { return "fallback failed" }

func TestAfterNext_ErrorTypeFromLastErrorOn2xx(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), "GET")

	r := gin.New()
	r.Use(func(c *gin.Context) {
		ictx := hooktest.NewMockHookContext(c)
		BeforeNext(ictx, c)
		c.Next()
		AfterNext(ictx)
	})
	r.GET("/users/:id", func(c *gin.Context) {
		_ = c.Error(errors.New("cache miss"))
		_ = c.Error(fallbackError{})
		c.String(http.StatusOK, "served stale data")
	})

	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	req = req.WithContext(trace.ContextWithSpan(context.Background(), span))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	span.End()

	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, codes.Error, ended.Status().Code)
	// The net/http server hook sets error.type only for 5xx, so on a 2xx the
	// gin hook is the only place it comes from.
	assert.Contains(t, ended.Attributes(), semconv.ErrorType(fallbackError{}))
}

func TestAfterNext_NoErrorsIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/ping", "/ping", span)

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)
	AfterNext(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestAfterNext_RecordsOnlyAtOutermostReturn(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newGinContextWithRoute(t, "GET", "/items/:id", "/items/7", span)
	ictx := hooktest.NewMockHookContext(c)

	// Simulate three nested middleware calling c.Next().
	BeforeNext(ictx, c)
	BeforeNext(ictx, c)
	BeforeNext(ictx, c)

	// Handler adds an error.
	_ = c.Error(errors.New("handler error"))

	// Inner two AfterNext calls — depth > 0, should not record.
	AfterNext(ictx)
	AfterNext(ictx)

	// Middleware adds an error after its c.Next() returned.
	_ = c.Error(errors.New("middleware cleanup error"))

	// Outermost AfterNext — depth == 0, should record both errors.
	AfterNext(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Contains(t, ended.Status().Description, "handler error")
	assert.Contains(t, ended.Status().Description, "middleware cleanup error")
	require.Len(t, ended.Events(), 2,
		"both errors must be recorded at the outermost return")
}

func TestAfterNext_NonRecordingSpanSkipsRecording(t *testing.T) {
	sr, _ := setupContextTracer(t)

	// No span attached — trace.SpanFromContext returns a non-recording no-op.
	c := newGinContextWithRoute(t, "GET", "/users/:id", "/users/42", nil)
	_ = c.Error(errors.New("should not be recorded"))

	ictx := hooktest.NewMockHookContext(c)
	BeforeNext(ictx, c)
	AfterNext(ictx)

	assert.Empty(t, sr.Ended(), "non-recording span must not produce any recorded spans")
}

// TestAfterNext_StatusDependsOnResponseCode runs real requests through a gin
// engine. A 4xx response is a client error, so the server span status stays
// unset and no exception is recorded. A 5xx response is a server failure.
func TestAfterNext_StatusDependsOnResponseCode(t *testing.T) {
	tests := []struct {
		status     int
		wantCode   codes.Code
		wantEvents int
	}{
		{http.StatusBadRequest, codes.Unset, 0},
		{http.StatusUnauthorized, codes.Unset, 0},
		{http.StatusNotFound, codes.Unset, 0},
		{499, codes.Unset, 0},
		{http.StatusInternalServerError, codes.Error, 1},
		{http.StatusServiceUnavailable, codes.Error, 1},
	}

	for _, tc := range tests {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			sr, tr := setupContextTracer(t)
			_, span := tr.Start(t.Context(), "GET")

			r := gin.New()
			r.Use(func(c *gin.Context) {
				ictx := hooktest.NewMockHookContext(c)
				BeforeNext(ictx, c)
				c.Next()
				AfterNext(ictx)
			})
			r.GET("/users/:id", func(c *gin.Context) {
				_ = c.AbortWithError(tc.status, errors.New("invalid user id"))
			})

			req := httptest.NewRequest(http.MethodGet, "/users/abc", nil)
			req = req.WithContext(trace.ContextWithSpan(t.Context(), span))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			span.End()

			require.Equal(t, tc.status, w.Code)
			require.Len(t, sr.Ended(), 1)
			ended := sr.Ended()[0]
			assert.Equal(t, tc.wantCode, ended.Status().Code)
			assert.Len(t, ended.Events(), tc.wantEvents)
		})
	}
}

func TestBeforeNext_RecordsRouteOnServerRouteHolder(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	ctx, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	var captured *gin.Context
	r := gin.New()
	r.GET("/g/users/:id", func(c *gin.Context) {
		captured = c
	})

	req := httptest.NewRequest(http.MethodGet, "/g/users/5", nil).WithContext(ctx)
	r.ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, captured)

	BeforeNext(hooktest.NewMockHookContext(captured), captured)
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/g/users/:id", got)
}

func TestBeforeNext_InnerDeeperRouteOverridesOuterGin(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	ctx, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	r := gin.New()
	r.Use(func(c *gin.Context) {
		ictx := hooktest.NewMockHookContext(c)
		BeforeNext(ictx, c)
		c.Next()
		AfterNext(ictx)
	})
	r.Any("/proxy/*path", func(c *gin.Context) {
		// Simulate an inner ServeMux resolved while inside the Gin handler.
		httpsemconv.EnterServerRoute(c.Request.Context())
		httpsemconv.SetServerRoute(c.Request.Context(), "/proxy/orders/{id}")
		httpsemconv.LeaveServerRoute(c.Request.Context())
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/proxy/orders/9", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/proxy/orders/{id}", got)
}

func TestBeforeNext_NestedUnderOuterRouterOverridesOuterRoute(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	ctx, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	httpsemconv.EnterServerRoute(ctx)
	httpsemconv.SetServerRoute(ctx, "/outer/*")

	r := gin.New()
	r.Use(func(c *gin.Context) {
		ictx := hooktest.NewMockHookContext(c)
		BeforeNext(ictx, c)
		c.Next()
		AfterNext(ictx)
	})
	r.GET("/g/users/:id", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/g/users/5", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	httpsemconv.LeaveServerRoute(ctx)

	require.Equal(t, http.StatusOK, w.Code)
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/g/users/:id", got)
}

// serveWithErrors runs a gin request whose handler records errs and responds
// with status, with a server route holder on the request context, and returns
// the error type the holder received.
func serveWithErrors(t *testing.T, span trace.Span, status int, errs ...error) (string, bool) {
	t.Helper()
	r := gin.New()
	r.Use(func(c *gin.Context) {
		ictx := hooktest.NewMockHookContext(c)
		BeforeNext(ictx, c)
		c.Next()
		AfterNext(ictx)
	})
	r.GET("/users/:id", func(c *gin.Context) {
		for _, err := range errs {
			_ = c.Error(err)
		}
		c.Status(status)
	})

	ctx := httpsemconv.WithServerRoute(trace.ContextWithSpan(t.Context(), span))
	req := httptest.NewRequest(http.MethodGet, "/users/42", nil).WithContext(ctx)
	r.ServeHTTP(httptest.NewRecorder(), req)
	return httpsemconv.ServerErrorType(ctx)
}

func TestAfterNext_RecordsErrorTypeForServerMetrics(t *testing.T) {
	_, tr := setupContextTracer(t)

	t.Run("2xx after errors gets the last error's type", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "GET")
		defer span.End()
		got, ok := serveWithErrors(t, span, http.StatusOK, errors.New("cache miss"), fallbackError{})
		require.True(t, ok)
		assert.Equal(t, semconv.ErrorType(fallbackError{}).Value.AsString(), got)
	})

	t.Run("unsampled span still records it", func(t *testing.T) {
		got, ok := serveWithErrors(t, trace.SpanFromContext(t.Context()), http.StatusOK, fallbackError{})
		require.True(t, ok, "the request metrics are recorded for unsampled requests too")
		assert.Equal(t, semconv.ErrorType(fallbackError{}).Value.AsString(), got)
	})

	t.Run("4xx records nothing", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "GET")
		defer span.End()
		_, ok := serveWithErrors(t, span, http.StatusBadRequest, errors.New("bad input"))
		assert.False(t, ok)
	})

	t.Run("no errors records nothing", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "GET")
		defer span.End()
		_, ok := serveWithErrors(t, span, http.StatusOK)
		assert.False(t, ok)
	})
}
