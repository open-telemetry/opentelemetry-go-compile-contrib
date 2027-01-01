// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/labstack/echo/v4"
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

func newEchoContextWithRoute(t *testing.T, method, routePattern, url string, span trace.Span) echo.Context {
	t.Helper()

	var captured echo.Context
	e := echo.New()
	e.Add(method, routePattern, func(c echo.Context) error {
		captured = c
		return nil
	})

	req := httptest.NewRequest(method, url, nil)
	if span != nil {
		req = req.WithContext(trace.ContextWithSpan(t.Context(), span))
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)

	require.NotNil(t, captured, "no handler was invoked; check route pattern and URL")
	return captured
}

// respondWithError runs what Echo runs after the error hooks:
// (*context).Error and the default error handler both end in
// DefaultHTTPErrorHandler, which writes the response.
func respondWithError(c echo.Context, err error) {
	c.Echo().DefaultHTTPErrorHandler(err, c)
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

func TestAfterFind_UpdatesSpanNameAndRoute(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	AfterFind(hooktest.NewMockHookContext(c))

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]

	assert.Equal(t, "GET /users/:id", ended.Name())

	attrs := map[string]any{}
	for _, a := range ended.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	assert.Equal(t, "/users/:id", attrs["http.route"])
}

func TestAfterFind_EmptyRouteIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/does-not-exist", nil).
		WithContext(trace.ContextWithSpan(t.Context(), span))
	c := e.NewContext(req, httptest.NewRecorder())

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name())
}

func TestAfterFind_IdempotentOnRepeatedFind(t *testing.T) {
	sr, tr := setupContextTracer(t)

	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/items/:id", "/items/7", span)
	ictx := hooktest.NewMockHookContext(c)

	AfterFind(ictx)
	AfterFind(ictx)
	AfterFind(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)

	var routeAttrCount int
	for _, a := range sr.Ended()[0].Attributes() {
		if string(a.Key) == "http.route" {
			routeAttrCount++
		}
	}
	assert.Equal(t, 1, routeAttrCount)
}

func TestAfterFind_NonRecordingSpanDoesNotBurnGate(t *testing.T) {
	sr, tr := setupContextTracer(t)

	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", nil)
	ictx := hooktest.NewMockHookContext(c)
	AfterFind(ictx)

	_, recording := tr.Start(t.Context(), "GET")
	c.SetRequest(c.Request().WithContext(
		trace.ContextWithSpan(c.Request().Context(), recording),
	))
	AfterFind(ictx)
	recording.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/:id", sr.Ended()[0].Name())
}

func TestAfterFind_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name())

	attrs := map[string]any{}
	for _, a := range sr.Ended()[0].Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	assert.NotContains(t, attrs, "http.route")
}

func TestAfterFind_NotInEnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name())
}

func TestAfterFind_MethodNotAllowedDoesNotSetRoute(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "POST")

	e := echo.New()
	e.GET("/users/:id", func(echo.Context) error { return nil })
	req := httptest.NewRequest(http.MethodPost, "/users/42", nil).
		WithContext(trace.ContextWithSpan(t.Context(), span))
	c := e.NewContext(req, httptest.NewRecorder())
	e.Router().Find(http.MethodPost, "/users/42", c)

	require.NotEmpty(t, c.Path(), "Find writes Path() on 405; that is the case under test")
	require.Equal(t,
		reflect.ValueOf(echo.MethodNotAllowedHandler).Pointer(),
		reflect.ValueOf(c.Handler()).Pointer(),
	)

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "POST", sr.Ended()[0].Name())
	for _, a := range sr.Ended()[0].Attributes() {
		assert.NotEqual(t, "http.route", string(a.Key))
	}
}

func TestAfterFind_MethodNotAllowedWithoutHeaderAllowKey(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "POST")

	e := echo.New()
	req := httptest.NewRequest(http.MethodPost, "/users/42", nil).
		WithContext(trace.ContextWithSpan(t.Context(), span))
	c := e.NewContext(req, httptest.NewRecorder())
	c.SetPath("/users/:id")
	c.SetHandler(echo.MethodNotAllowedHandler)
	require.Nil(t, c.Get(echo.ContextKeyHeaderAllow))

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "POST", sr.Ended()[0].Name())
	for _, a := range sr.Ended()[0].Attributes() {
		assert.NotEqual(t, "http.route", string(a.Key))
	}
}

func TestAfterFind_InEnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	AfterFind(hooktest.NewMockHookContext(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/:id", sr.Ended()[0].Name())
}

func TestBeforeError_RecordsError(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("db connection lost")
	BeforeError(hooktest.NewMockHookContext(c), c, err)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Contains(t, ended.Status().Description, "db connection lost")
	require.Len(t, ended.Events(), 1)
	assert.Equal(t, "exception", ended.Events()[0].Name)
}

func TestBeforeError_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("db connection lost")
	BeforeError(hooktest.NewMockHookContext(c), c, err)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestBeforeError_InEnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("db connection lost")
	BeforeError(hooktest.NewMockHookContext(c), c, err)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Error, sr.Ended()[0].Status().Code)
}

func TestBeforeError_NilErrorIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/ping", "/ping", span)

	BeforeError(hooktest.NewMockHookContext(c), c, nil)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestBeforeDefaultHTTPErrorHandler_DisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("handler returned error")
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), err, c)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestBeforeDefaultHTTPErrorHandler_InEnabledList(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,echo")

	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("handler returned error")
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), err, c)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Error, sr.Ended()[0].Status().Code)
}

func TestBeforeDefaultHTTPErrorHandler_RecordsReturnedError(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	err := errors.New("handler returned error")
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), err, c)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Contains(t, ended.Status().Description, "handler returned error")
	require.Len(t, ended.Events(), 1)
}

func TestBeforeDefaultHTTPErrorHandler_Skips4xx(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	BeforeDefaultHTTPErrorHandler(
		hooktest.NewMockHookContext(c),
		echo.New(),
		echo.NewHTTPError(http.StatusNotFound, "missing"),
		c,
	)
	respondWithError(c, echo.NewHTTPError(http.StatusNotFound, "missing"))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestBeforeDefaultHTTPErrorHandler_NestedInternal4xxSkipped(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	outer := echo.NewHTTPError(http.StatusInternalServerError, "wrapper")
	outer.Internal = echo.NewHTTPError(http.StatusNotFound, "missing")
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), outer, c)
	respondWithError(c, outer)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestBeforeDefaultHTTPErrorHandler_NestedInternal5xxRecorded(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	outer := echo.NewHTTPError(http.StatusNotFound, "wrapper")
	outer.Internal = echo.NewHTTPError(http.StatusInternalServerError, "boom")
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), outer, c)
	respondWithError(c, outer)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Error, sr.Ended()[0].Status().Code)
	require.Len(t, sr.Ended()[0].Events(), 1)
}

// findRoute runs the router the way (*Echo).ServeHTTP does, then the AfterFind
// hook, and returns the request's Context.
func findRoute(e *echo.Echo, method, url string, span trace.Span) echo.Context {
	req := httptest.NewRequest(method, url, nil).
		WithContext(trace.ContextWithSpan(context.Background(), span))
	c := e.NewContext(req, httptest.NewRecorder())
	e.Router().Find(method, req.URL.Path, c)
	AfterFind(hooktest.NewMockHookContext(c))
	return c
}

func TestAfterFind_WrappedHandlerRecordsErrorWithCustomErrorHandler(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")

	e := echo.New()
	var customCalled bool
	e.HTTPErrorHandler = func(_ error, c echo.Context) {
		customCalled = true
		_ = c.NoContent(http.StatusInternalServerError)
	}
	e.GET("/users/:id", func(echo.Context) error { return errors.New("handler returned error") })

	c := findRoute(e, http.MethodGet, "/users/42", span)
	err := c.Handler()(c)
	require.Error(t, err)
	e.HTTPErrorHandler(err, c)
	span.End()

	assert.True(t, customCalled)
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET /users/:id", ended.Name())
	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Len(t, ended.Events(), 1)
}

func TestAfterFind_WrappedHandlerSkips4xx(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")

	e := echo.New()
	e.GET("/users/:id", func(echo.Context) error { return echo.ErrNotFound })

	c := findRoute(e, http.MethodGet, "/users/42", span)
	require.ErrorIs(t, c.Handler()(c), echo.ErrNotFound)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

func TestAfterFind_DisabledDoesNotWrapHandler(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "echo")
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")

	e := echo.New()
	e.GET("/users/:id", func(echo.Context) error { return errors.New("boom") })

	c := findRoute(e, http.MethodGet, "/users/42", span)
	require.Error(t, c.Handler()(c))
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
}

func TestAfterFind_ConcurrentRequestsShareEcho(t *testing.T) {
	// Run with -race: the hooks must not write to the shared *echo.Echo.
	sr, tr := setupContextTracer(t)

	e := echo.New()
	e.HTTPErrorHandler = func(_ error, c echo.Context) {
		_ = c.NoContent(http.StatusInternalServerError)
	}
	e.GET("/users/:id", func(echo.Context) error { return errors.New("boom") })

	const n = 32
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, span := tr.Start(t.Context(), "GET")
			defer span.End()
			c := findRoute(e, http.MethodGet, "/users/42", span)
			if err := c.Handler()(c); err != nil {
				e.HTTPErrorHandler(err, c)
			}
		})
	}
	wg.Wait()

	require.Len(t, sr.Ended(), n)
	for _, s := range sr.Ended() {
		assert.Equal(t, "GET /users/:id", s.Name())
		assert.Equal(t, codes.Error, s.Status().Code)
		assert.Len(t, s.Events(), 1)
	}
}

func TestRecordRequestError_IdempotentAcrossBothHooks(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)
	err := errors.New("db connection lost")

	BeforeError(hooktest.NewMockHookContext(c), c, err)
	BeforeDefaultHTTPErrorHandler(hooktest.NewMockHookContext(c), echo.New(), err, c)
	respondWithError(c, err)
	span.End()

	require.Len(t, sr.Ended(), 1)
	assert.Len(t, sr.Ended()[0].Events(), 1)
}

func TestBeforeError_NonRecordingSpanSkipsRecording(t *testing.T) {
	sr, _ := setupContextTracer(t)
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", nil)

	BeforeError(hooktest.NewMockHookContext(c), c, errors.New("should not be recorded"))

	assert.Empty(t, sr.Ended())
}

var errValidation = errors.New("name is required")

// newEchoWithStatusMappingHandler returns an Echo whose custom error handler
// maps errValidation to status and every other error to 500, the way
// applications commonly turn domain errors into client errors.
func newEchoWithStatusMappingHandler(status int) *echo.Echo {
	e := echo.New()
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if errors.Is(err, errValidation) {
			_ = c.String(status, err.Error())
			return
		}
		_ = c.NoContent(http.StatusInternalServerError)
	}
	return e
}

func TestRecordRequestError_StatusFollowsCustomErrorHandler(t *testing.T) {
	tests := []struct {
		status     int
		wantCode   codes.Code
		wantEvents int
	}{
		{status: http.StatusBadRequest, wantCode: codes.Unset},
		{status: http.StatusNotFound, wantCode: codes.Unset},
		{status: http.StatusUnprocessableEntity, wantCode: codes.Unset},
		{status: 499, wantCode: codes.Unset},
		{status: http.StatusInternalServerError, wantCode: codes.Error, wantEvents: 1},
		{status: http.StatusServiceUnavailable, wantCode: codes.Error, wantEvents: 1},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("status_%d", tt.status), func(t *testing.T) {
			sr, tr := setupContextTracer(t)
			_, span := tr.Start(t.Context(), "POST")

			e := newEchoWithStatusMappingHandler(tt.status)
			e.POST("/users", func(echo.Context) error {
				return fmt.Errorf("validate user: %w", errValidation)
			})

			c := findRoute(e, http.MethodPost, "/users", span)
			err := c.Handler()(c)
			require.Error(t, err)
			e.HTTPErrorHandler(err, c)
			span.End()

			require.Equal(t, tt.status, c.Response().Status)
			require.Len(t, sr.Ended(), 1)
			ended := sr.Ended()[0]
			assert.Equal(t, tt.wantCode, ended.Status().Code)
			assert.Len(t, ended.Events(), tt.wantEvents)
		})
	}
}

func TestBeforeError_CustomErrorHandler4xxLeavesStatusUnset(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "POST")

	e := newEchoWithStatusMappingHandler(http.StatusBadRequest)
	e.POST("/users", func(c echo.Context) error {
		err := fmt.Errorf("validate user: %w", errValidation)
		// (*context).Error runs BeforeError, then the custom handler.
		BeforeError(hooktest.NewMockHookContext(c), c, err)
		c.Error(err)
		return nil
	})

	c := findRoute(e, http.MethodPost, "/users", span)
	require.NoError(t, c.Handler()(c))
	span.End()

	require.Equal(t, http.StatusBadRequest, c.Response().Status)
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, codes.Unset, sr.Ended()[0].Status().Code)
	assert.Empty(t, sr.Ended()[0].Events())
}

// finishRequest does what the code otelc.yaml injects at the end of
// (*Echo).ServeHTTP does.
func finishRequest(c echo.Context) {
	if finish, ok := c.Get(errFinishKey).(func()); ok {
		c.Set(errFinishKey, nil)
		finish()
	}
}

func TestRecordRequestError_NoOpCustomErrorHandlerRecordsError(t *testing.T) {
	for _, viaContextError := range []bool{false, true} {
		t.Run(fmt.Sprintf("context_error_%t", viaContextError), func(t *testing.T) {
			sr, tr := setupContextTracer(t)
			_, span := tr.Start(t.Context(), "POST")

			e := echo.New()
			e.HTTPErrorHandler = func(error, echo.Context) {}
			e.POST("/users", func(c echo.Context) error {
				err := fmt.Errorf("validate user: %w", errValidation)
				if !viaContextError {
					return err
				}
				BeforeError(hooktest.NewMockHookContext(c), c, err)
				c.Error(err)
				return nil
			})

			c := findRoute(e, http.MethodPost, "/users", span)
			if err := c.Handler()(c); err != nil {
				e.HTTPErrorHandler(err, c)
			}
			finishRequest(c)
			span.End()

			require.False(t, c.Response().Committed)
			require.Len(t, sr.Ended(), 1)
			ended := sr.Ended()[0]
			assert.Equal(t, codes.Error, ended.Status().Code)
			assert.Len(t, ended.Events(), 1)
			// No 5xx response, so the net/http server hook adds no error.type.
			assert.Contains(t, ended.Attributes(),
				semconv.ErrorType(fmt.Errorf("validate user: %w", errValidation)))
		})
	}
}

func TestRecordRequestError_ResponseWrittenAfterContextError(t *testing.T) {
	tests := []struct {
		status     int
		wantCode   codes.Code
		wantEvents int
	}{
		{status: http.StatusOK, wantCode: codes.Error, wantEvents: 1},
		{status: http.StatusBadRequest, wantCode: codes.Unset},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("status_%d", tt.status), func(t *testing.T) {
			sr, tr := setupContextTracer(t)
			_, span := tr.Start(t.Context(), "POST")

			e := echo.New()
			e.HTTPErrorHandler = func(error, echo.Context) {}
			e.POST("/users", func(c echo.Context) error {
				err := fmt.Errorf("validate user: %w", errValidation)
				BeforeError(hooktest.NewMockHookContext(c), c, err)
				c.Error(err)
				// The no-op error handler wrote nothing, so the handler answers.
				return c.String(tt.status, "done")
			})

			c := findRoute(e, http.MethodPost, "/users", span)
			require.NoError(t, c.Handler()(c))
			finishRequest(c)
			span.End()

			require.Equal(t, tt.status, c.Response().Status)
			require.Len(t, sr.Ended(), 1)
			ended := sr.Ended()[0]
			assert.Equal(t, tt.wantCode, ended.Status().Code)
			assert.Len(t, ended.Events(), tt.wantEvents)
			hasErrorType := false
			for _, kv := range ended.Attributes() {
				hasErrorType = hasErrorType || kv.Key == semconv.ErrorTypeKey
			}
			assert.Equal(t, tt.wantCode == codes.Error, hasErrorType)
		})
	}
}

func TestRecordRequestError_AlreadyCommittedResponse(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		wantCode   codes.Code
		wantEvents int
	}{
		{name: "4xx already sent", status: http.StatusBadRequest, wantCode: codes.Unset},
		{name: "2xx already sent", status: http.StatusOK, wantCode: codes.Error, wantEvents: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sr, tr := setupContextTracer(t)
			_, span := tr.Start(t.Context(), "GET")

			e := echo.New()
			e.GET("/users/:id", func(c echo.Context) error {
				_ = c.NoContent(tt.status)
				return errors.New("failed after writing the response")
			})

			c := findRoute(e, http.MethodGet, "/users/42", span)
			require.Error(t, c.Handler()(c))
			span.End()

			require.Len(t, sr.Ended(), 1)
			assert.Equal(t, tt.wantCode, sr.Ended()[0].Status().Code)
			assert.Len(t, sr.Ended()[0].Events(), tt.wantEvents)
		})
	}
}

// nilResponseContext is an echo.Context that has no *echo.Response, as a
// custom Context implementation might return.
type nilResponseContext struct {
	echo.Context
}

func (nilResponseContext) Response() *echo.Response { return nil }

func TestRecordRequestError_NilResponseRecordsError(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(t.Context(), "GET")
	c := newEchoContextWithRoute(t, http.MethodGet, "/users/:id", "/users/42", span)

	recordRequestError(nilResponseContext{Context: c}, errors.New("db connection lost"))
	span.End()

	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, codes.Error, ended.Status().Code)
	assert.Contains(t, ended.Status().Description, "db connection lost")
	assert.Len(t, ended.Events(), 1)
}

func TestAfterFind_RecordsRouteOnServerRouteHolder(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	ctx, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	var captured echo.Context
	e := echo.New()
	e.GET("/e/items/:id", func(c echo.Context) error {
		captured = c
		return nil
	})

	req := httptest.NewRequest(http.MethodGet, "/e/items/8", nil).WithContext(ctx)
	e.ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, captured)

	AfterFind(hooktest.NewMockHookContext(captured))
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/e/items/:id", got)
}

func TestServeHTTP_InnerDeeperRouteOverridesOuterEcho(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	_, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	e := echo.New()
	e.GET("/e/*", func(c echo.Context) error {
		// AfterFind resolved Echo's outer route before invoking the handler.
		AfterFind(hooktest.NewMockHookContext(c))
		// Inner ServeMux runs inside Echo's handler at a deeper nesting depth.
		httpsemconv.EnterServerRoute(c.Request().Context())
		httpsemconv.SetServerRoute(c.Request().Context(), "/e/items/{id}")
		httpsemconv.LeaveServerRoute(c.Request().Context())
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/e/items/8", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	serveCtx := hooktest.NewMockHookContext(e, rec, req)
	BeforeServeHTTP(serveCtx, e, rec, req)
	e.ServeHTTP(rec, req)
	AfterServeHTTP(serveCtx)

	require.Equal(t, http.StatusOK, rec.Code)
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/e/items/{id}", got)
}

func TestServeHTTP_DisabledAndNilSafe(t *testing.T) {
	assert.NotPanics(t, func() {
		BeforeServeHTTP(nil, nil, nil, nil)
		BeforeServeHTTP(hooktest.NewMockHookContext(), nil, nil, nil)
		AfterServeHTTP(nil)
		AfterServeHTTP(hooktest.NewMockHookContext())
	})

	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "echo")
	ctx := httpsemconv.WithServerRoute(t.Context())
	e := echo.New()
	req := httptest.NewRequest(http.MethodGet, "/e/items/8", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	serveCtx := hooktest.NewMockHookContext(e, rec, req)
	BeforeServeHTTP(serveCtx, e, rec, req)
	AfterServeHTTP(serveCtx)
}

func TestServeHTTP_NestedUnderOuterRouterOverridesOuterRoute(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(t.Context())
	_, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	httpsemconv.EnterServerRoute(ctx)
	httpsemconv.SetServerRoute(ctx, "/outer/*")

	e := echo.New()
	e.GET("/e/items/:id", func(c echo.Context) error {
		AfterFind(hooktest.NewMockHookContext(c))
		return c.NoContent(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/e/items/8", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	serveCtx := hooktest.NewMockHookContext(e, rec, req)
	BeforeServeHTTP(serveCtx, e, rec, req)
	e.ServeHTTP(rec, req)
	AfterServeHTTP(serveCtx)
	httpsemconv.LeaveServerRoute(ctx)

	require.Equal(t, http.StatusOK, rec.Code)
	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/e/items/:id", got)
}

// serveEchoError runs a POST /users request whose handler reports err through
// c.Error and then answers with status (0 means it writes nothing), with a
// server route holder on the request context. It returns the error type the
// holder received.
func serveEchoError(t *testing.T, span trace.Span, status int) (string, bool) {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = func(error, echo.Context) {}
	e.POST("/users", func(c echo.Context) error {
		err := fmt.Errorf("validate user: %w", errValidation)
		BeforeError(hooktest.NewMockHookContext(c), c, err)
		c.Error(err)
		if status == 0 {
			return nil
		}
		return c.String(status, "done")
	})

	ctx := httpsemconv.WithServerRoute(trace.ContextWithSpan(t.Context(), span))
	req := httptest.NewRequest(http.MethodPost, "/users", nil).WithContext(ctx)
	c := e.NewContext(req, httptest.NewRecorder())
	e.Router().Find(http.MethodPost, req.URL.Path, c)
	AfterFind(hooktest.NewMockHookContext(c))
	require.NoError(t, c.Handler()(c))
	finishRequest(c)
	return httpsemconv.ServerErrorType(ctx)
}

func TestRecordRequestError_RecordsErrorTypeForServerMetrics(t *testing.T) {
	_, tr := setupContextTracer(t)
	want := semconv.ErrorType(fmt.Errorf("validate user: %w", errValidation)).Value.AsString()

	t.Run("200 after the error", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "POST")
		defer span.End()
		got, ok := serveEchoError(t, span, http.StatusOK)
		require.True(t, ok)
		assert.Equal(t, want, got)
	})

	t.Run("implicit 200 when nothing is written", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "POST")
		defer span.End()
		got, ok := serveEchoError(t, span, 0)
		require.True(t, ok)
		assert.Equal(t, want, got)
	})

	t.Run("unsampled span still records it", func(t *testing.T) {
		got, ok := serveEchoError(t, trace.SpanFromContext(t.Context()), http.StatusOK)
		require.True(t, ok, "the request metrics are recorded for unsampled requests too")
		assert.Equal(t, want, got)
	})

	t.Run("4xx records nothing", func(t *testing.T) {
		_, span := tr.Start(t.Context(), "POST")
		defer span.End()
		_, ok := serveEchoError(t, span, http.StatusBadRequest)
		assert.False(t, ok)
	})
}
