// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"reflect"

	"github.com/labstack/echo/v4"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Keys stored on echo.Context. Reserved by this package.
const (
	routeSetKey       = "otel.echo.route.set"
	errRecordedKey    = "otel.echo.err.recorded"
	handlerWrappedKey = "otel.echo.handler.wrapped"
	// errFinishKey holds a func that the code otelc.yaml injects at the end
	// of (*Echo).ServeHTTP runs. The string must match otelc.yaml.
	errFinishKey = "otel.echo.err.finish"
)

// BeforeServeHTTP runs before (*Echo).ServeHTTP and enters a routing scope on
// the request context so deeper nested routers take precedence over Echo's
// outer route.
func BeforeServeHTTP(ictx hook.HookContext, _ *echo.Echo, _ http.ResponseWriter, r *http.Request) {
	if !runtime.Ready() || !enabler.Enable() || ictx == nil || r == nil {
		return
	}
	ictx.SetData(r)
	httpsemconv.EnterServerRoute(r.Context())
}

// AfterServeHTTP runs after (*Echo).ServeHTTP and exits the routing scope
// entered by BeforeServeHTTP.
func AfterServeHTTP(ictx hook.HookContext) {
	if !runtime.Ready() || ictx == nil {
		return
	}
	if r, ok := ictx.GetData().(*http.Request); ok && r != nil {
		httpsemconv.LeaveServerRoute(r.Context())
	}
}

// AfterFind runs after (*Router).Find. The router has set Context.Path()
// to the matched template, or left it empty when nothing matched.
func AfterFind(ictx hook.HookContext) {
	// A request served during package initialization is skipped. See
	// runtime.Ready.
	if !runtime.Ready() || !enabler.Enable() {
		return
	}

	c := firstEchoContext(ictx)
	if c == nil {
		return
	}
	req := c.Request()
	if req == nil {
		return
	}

	// matchedRoute compares c.Handler() with Echo's 404/405 handlers, so it
	// must run before wrapHandler replaces it.
	route := c.Path()
	matched := route != "" && matchedRoute(c)
	wrapHandler(c)
	if !matched || c.Get(routeSetKey) != nil {
		return
	}

	httpsemconv.SetServerRoute(req.Context(), route)

	span := trace.SpanFromContext(req.Context())
	if !span.IsRecording() {
		return
	}

	c.Set(routeSetKey, struct{}{})
	span.SetName(httpsemconv.HTTPServerSpanName(req.Method, route))
	span.SetAttributes(semconv.HTTPRoute(route))
	logger.Debug("echo route resolved", "route", route)
}

// BeforeError runs before (*context).Error. The receiver is unexported, so
// the hook takes any and asserts to echo.Context.
func BeforeError(_ hook.HookContext, recv any, err error) {
	if !runtime.Ready() || !enabler.Enable() {
		return
	}
	c, _ := recv.(echo.Context)
	recordRequestError(c, err)
}

// BeforeDefaultHTTPErrorHandler runs before (*Echo).DefaultHTTPErrorHandler.
// It covers errors returned by global middleware, which run outside the
// handler that wrapHandler wraps.
func BeforeDefaultHTTPErrorHandler(_ hook.HookContext, _ *echo.Echo, err error, c echo.Context) {
	if !runtime.Ready() || !enabler.Enable() {
		return
	}
	recordRequestError(c, err)
}

// wrapHandler records the error returned by the request's handler, so
// `return err` is recorded even with a custom e.HTTPErrorHandler. It changes
// only this request's Context, never the shared *echo.Echo.
func wrapHandler(c echo.Context) {
	if c.Get(handlerWrappedKey) != nil {
		return
	}
	next := c.Handler()
	if next == nil {
		return
	}
	c.Set(handlerWrappedKey, struct{}{})
	c.SetHandler(func(c echo.Context) error {
		err := next(c)
		if err != nil {
			recordRequestError(c, err)
		}
		return err
	})
}

// recordRequestError marks the server span as failed for err, unless the
// response sent for it is a 4xx. Semantic conventions require a server span
// to leave its status unset for 4xx responses.
//
// A custom e.HTTPErrorHandler chooses the status code only after the error is
// returned, for example 400 for a validation error. So when the response is
// not committed yet, the decision is deferred to Response.Before, which runs
// once the final status is set. The callback list is reset for every request,
// so nothing is shared between requests. If the error handler writes nothing,
// Response.Before never runs and net/http sends an implicit 200, so the error
// is recorded at the end of the request instead.
func recordRequestError(c echo.Context, err error) {
	if err == nil || c == nil || c.Request() == nil {
		return
	}
	if he, ok := effectiveHTTPError(err); ok && he.Code < 500 {
		return
	}
	if c.Get(errRecordedKey) != nil {
		return
	}
	// The span may be unsampled: the request metrics still need error.type,
	// and the span calls are no-ops then.
	ctx := c.Request().Context()
	span := trace.SpanFromContext(ctx)
	c.Set(errRecordedKey, struct{}{})

	resp := c.Response()
	if resp == nil {
		setSpanError(ctx, span, err)
		return
	}
	if resp.Committed {
		if !isClientErrorStatus(resp.Status) {
			setSpanError(ctx, span, err)
		}
		return
	}
	resp.Before(func() {
		if !isClientErrorStatus(resp.Status) {
			setSpanError(ctx, span, err)
		}
	})
	c.Set(errFinishKey, func() {
		if !resp.Committed {
			setSpanError(ctx, span, err)
		}
	})
}

func setSpanError(ctx context.Context, span trace.Span, err error) {
	span.SetStatus(codes.Error, err.Error())
	span.RecordError(err)
	// A failed request needs error.type. The net/http server hook sets it
	// only for a 5xx response, later, so it replaces this value then. It also
	// adds this value to the request metrics for any other response.
	errorType := semconv.ErrorType(err)
	span.SetAttributes(errorType)
	httpsemconv.SetServerErrorType(ctx, errorType.Value.AsString())
}

func isClientErrorStatus(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError
}

// effectiveHTTPError follows DefaultHTTPErrorHandler: one Internal unwrap
// when that value is also *echo.HTTPError.
func effectiveHTTPError(err error) (*echo.HTTPError, bool) {
	he, ok := err.(*echo.HTTPError)
	if !ok {
		return nil, false
	}
	if herr, ok := he.Internal.(*echo.HTTPError); ok {
		he = herr
	}
	return he, true
}

func firstEchoContext(ictx hook.HookContext) echo.Context {
	if ictx == nil {
		return nil
	}
	for i := 0; i < ictx.GetParamCount(); i++ {
		c, ok := ictx.GetParam(i).(echo.Context)
		if ok && c != nil {
			return c
		}
	}
	return nil
}

// matchedRoute is false for Echo's default 404/405 handlers. Find still
// writes Path() when a path node exists but the method does not (405).
// Compare handler pointers; ContextKeyHeaderAllow is not in early v4.
func matchedRoute(c echo.Context) bool {
	h := c.Handler()
	if h == nil {
		return false
	}
	// Go forbids func == func except vs nil.
	hp := reflect.ValueOf(h).Pointer()
	if hp == reflect.ValueOf(echo.NotFoundHandler).Pointer() {
		return false
	}
	return hp != reflect.ValueOf(echo.MethodNotAllowedHandler).Pointer()
}
