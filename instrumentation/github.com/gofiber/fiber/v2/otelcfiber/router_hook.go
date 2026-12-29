// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"reflect"
	"strings"

	"github.com/gofiber/fiber/v2"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// stateLocalKey is the key under which the per-request *requestState (or a
// skipState sentinel for skipped exporter requests) lives in (*fiber.Ctx).Locals.
// It stays a plain string to keep working with older Fiber v2 releases.
const stateLocalKey = "otelc.fiber.request.state"

// skipState marks a request skipped on the outermost frame so re-entered
// (*App).next frames stay skipped even if middleware mutates User-Agent.
type skipState struct{}

// skipFrame marks the outermost HookContext of a skipped exporter request so
// AfterNext removes the Locals sentinel once the outermost (*App).next returns.
type skipFrame struct{}

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// requestState is shared by every (*App).next frame of one request. Fiber
// re-enters the router rather than looping: a middleware that calls c.Next()
// runs (*Ctx).Next, which calls (*App).next again once the current route's
// handler stack is exhausted. Only the outermost frame corresponds to the
// request as a whole, so the span is opened and closed there; the frame stack
// tracks which call of (*App).next was the leaf that decided routing.
type requestState struct {
	currentFrame *hookData
	routeMatched bool
}

// hookData is the per-frame state passed from BeforeNext to AfterNext through
// a single HookContext.SetData call. A strong type avoids the map allocation
// and string hashing of SetKeyData.
type hookData struct {
	state       *requestState
	parent      *hookData
	isOutermost bool
	calledChild bool
	span        trace.Span
	reqMethod   string
	reqBodySize int64
}

// headerCarrier adapts the incoming Fiber request headers to the propagation
// API. Fiber is built on fasthttp, not net/http, so propagation.HeaderCarrier
// is not usable here. Going through *fiber.Ctx rather than the underlying
// *fasthttp.RequestHeader keeps fasthttp out of this module's direct
// dependencies: naming the type would require the import, calling methods on it
// does not.
type headerCarrier struct {
	c *fiber.Ctx
}

// Get returns an independent copy of the header value rather than calling
// (*fiber.Ctx).Get, which aliases fasthttp's pooled request buffer under
// Fiber's default Immutable: false setting. Propagators such as
// trace.ParseTraceState retain substrings of the returned value inside the
// SpanContext beyond the request lifecycle.
func (h headerCarrier) Get(key string) string {
	return string(h.c.Request().Header.Peek(key))
}

func (h headerCarrier) Set(key, value string) { h.c.Request().Header.Set(key, value) }

func (h headerCarrier) Keys() []string {
	keys := make([]string, 0, h.c.Request().Header.Len())
	h.c.Request().Header.VisitAll(func(key, _ []byte) {
		keys = append(keys, string(key))
	})
	return keys
}

// BeforeNext runs before (*App).next, Fiber's router entry point.
//
// (*App).handler calls it at least once per request, before any handler or
// middleware runs, which is why the server span is created here rather than in
// (*Ctx).Next: a route with a single handler and no middleware never calls
// c.Next(), so a hook on that method sees no traffic at all.
//
//nolint:spancheck // span ownership transfers to AfterNext through hookData
func BeforeNext(ictx hook.HookContext, _ *fiber.App, c *fiber.Ctx) {
	if ictx == nil || !runtime.Ready() || !enabler.Enable() || c == nil || c.Context() == nil {
		return
	}

	switch existing := c.Locals(stateLocalKey).(type) {
	case skipState:
		// Outermost frame already skipped this exporter request; keep the
		// decision sticky even if a middleware removes or rewrites User-Agent.
		return
	case *requestState:
		if existing != nil {
			// Re-entered through (*Ctx).Next or (*Ctx).RestartRouting. The current
			// frame is no longer a leaf, so push a child frame for this call.
			if parent := existing.currentFrame; parent != nil {
				parent.calledChild = true
			}
			frame := &hookData{
				state:  existing,
				parent: existing.currentFrame,
			}
			existing.currentFrame = frame
			ictx.SetData(frame)
			return
		}
	}

	// Only the outermost frame checks the User-Agent, so a middleware that
	// rewrites the header cannot turn an already-traced request into a skipped
	// one or an already-skipped exporter request into a traced one. Requests
	// from an OpenTelemetry OTLP/HTTP exporter are marked skipped before any
	// requestState or span is created, so an instrumented receiver does not
	// trace its own exports in a loop.
	ua := c.Get(fiber.HeaderUserAgent)
	if httpsemconv.IsOTELExporterUserAgent(ua) {
		c.Locals(stateLocalKey, skipState{})
		ictx.SetData(skipFrame{})
		return
	}

	initInstrumentation()

	ctx := propagator.Extract(c.UserContext(), headerCarrier{c: c})

	// The route pattern is not known yet: (*App).next assigns c.route only once
	// it has found a match. The span is named for the method alone here and
	// renamed in AfterNext, which is the same low-cardinality
	// "{method} {route}" shape the HTTP conventions ask for.
	method := cloneMethod(c.Method())
	attrs := requestTraceAttrs(c, method, ua)

	ctx, span := tracer.Start(ctx, httpsemconv.HTTPServerSpanName(method, ""),
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attrs...),
	)

	// Hand the span down so anything the handler calls nests under it.
	c.SetUserContext(ctx)

	state := &requestState{}
	frame := &hookData{
		state:       state,
		isOutermost: true,
		span:        span,
		reqMethod:   method,
		reqBodySize: requestBodySize(c),
	}
	state.currentFrame = frame
	c.Locals(stateLocalKey, state)
	ictx.SetData(frame)
}

// AfterNext runs after (*App).next returns. matched reports whether any route
// matched; nextErr is the error a handler or the router produced.
func AfterNext(ictx hook.HookContext, matched bool, nextErr error) {
	if ictx == nil {
		return
	}

	if _, skipped := ictx.GetData().(skipFrame); skipped {
		if c, _ := ictx.GetParam(1).(*fiber.Ctx); c != nil && c.Context() != nil {
			c.Locals(stateLocalKey, nil)
		}
		return
	}

	frame, ok := ictx.GetData().(*hookData)
	if !ok || frame == nil || frame.state == nil {
		return
	}

	state := frame.state
	state.currentFrame = frame.parent
	if !frame.calledChild {
		// Only the leaf frame decides the routing outcome. A frame that called
		// into a child must never overwrite what the deepest call observed.
		//
		// (*App).next never returns (false, nil) normally: a match returns
		// (true, err), and a miss returns (false, 404/405 err). Seeing
		// (false, nil) means a handler panicked before (*App).next reached its
		// return statement, leaving the trampoline's deferred AfterNext with
		// zero-valued return slots. Because Fiber runs no user code inside
		// (*App).next before binding c.route, a valid route with handlers on c
		// proves routing matched (including when RestartRouting re-matches the
		// same *fiber.Route pointer).
		routeMatched := matched
		if !matched && nextErr == nil {
			leafCtx, _ := ictx.GetParam(1).(*fiber.Ctx)
			routeMatched = matchedRoute(leafCtx, true) != ""
		}
		state.routeMatched = routeMatched
	}

	if !frame.isOutermost {
		return
	}

	span := frame.span
	if span != nil {
		defer span.End()
	}

	// GetParam(0) is the *fiber.App receiver, GetParam(1) the *fiber.Ctx.
	c, _ := ictx.GetParam(1).(*fiber.Ctx)
	if c == nil || c.Context() == nil {
		return
	}
	defer c.Locals(stateLocalKey, nil)

	if span == nil || !span.IsRecording() {
		return
	}

	app, _ := ictx.GetParam(0).(*fiber.App)
	status, known := responseStatus(c, app, nextErr)
	route := matchedRoute(c, state.routeMatched)

	if route != "" {
		span.SetName(httpsemconv.HTTPServerSpanName(frame.reqMethod, route))
	}
	span.SetAttributes(responseTraceAttrs(responseAttrInfo{
		statusCode:   status,
		statusKnown:  known,
		route:        route,
		reqBodySize:  frame.reqBodySize,
		respBodySize: responseBodySize(c, nextErr),
		err:          nextErr,
	})...)

	recordSpanError(span, status, known, nextErr)
}

// matchedRoute returns the route template when routing ended in a match.
// Fiber's (*Ctx).Route returns a fallback object carrying the raw request path
// when nothing matched; requiring handlers and a non-empty path filters it out.
func matchedRoute(c *fiber.Ctx, routeMatched bool) string {
	if !routeMatched || c == nil || c.Context() == nil {
		return ""
	}
	route := c.Route()
	if route == nil || len(route.Handlers) == 0 || route.Path == "" {
		return ""
	}
	return route.Path
}

// recordSpanError marks the span failed only for server failures or errors
// whose status cannot be known. A 4xx response is the client's problem and the
// HTTP conventions leave such spans Unset without recording an exception.
func recordSpanError(span trace.Span, status int, known bool, nextErr error) {
	switch {
	case !known && nextErr != nil:
		span.SetStatus(codes.Error, statusMessage(nextErr))
		span.RecordError(nextErr)
	case known && status >= fiber.StatusInternalServerError:
		span.SetStatus(codes.Error, statusMessage(nextErr))
		if nextErr != nil {
			span.RecordError(nextErr)
		}
	}
}

// responseStatus reports the status the client will actually receive, and
// whether that status is knowable from inside this hook at all.
//
// (*App).next returns its error to (*App).handler, which only then runs the
// application's error handler and writes a status. This hook is inside that
// window, so the recorded response still holds whatever was set before the
// error, usually 200. Deriving the status from the error instead keeps 404,
// 405 and handler failures from being reported as successes.
func responseStatus(c *fiber.Ctx, app *fiber.App, nextErr error) (int, bool) {
	if nextErr == nil {
		return c.Response().StatusCode(), true
	}
	// Every error-derived status below describes what fiber.DefaultErrorHandler
	// would write. A configured Config.ErrorHandler may map any error, including
	// a *fiber.Error, to any status, and it runs after (*App).next returns, so
	// there is nothing this hook can observe. Report no code rather than a wrong
	// one. A mounted sub-app's own ErrorHandler is the exception this check
	// cannot see; see usesDefaultErrorHandler.
	if !usesDefaultErrorHandler(app) {
		return 0, false
	}
	var fiberErr *fiber.Error
	if errors.As(nextErr, &fiberErr) {
		return fiberErr.Code, true
	}
	return fiber.StatusInternalServerError, true
}

// usesDefaultErrorHandler reports whether app still maps errors to statuses the
// way responseStatus assumes. Function values are not comparable, so the check
// is on the code pointer.
//
// Only the root app's handler can be checked. A sub-app mounted with
// app.Mount can set its own Config.ErrorHandler, and (*App).ErrorHandler
// dispatches to it by path prefix, but (*App).next only sees the root App and
// the mount table is unexported. For routes under such a sub-app, the status
// recorded here can differ from what the sub-app's handler writes.
func usesDefaultErrorHandler(app *fiber.App) bool {
	if app == nil {
		return false
	}
	handler := app.Config().ErrorHandler
	if handler == nil {
		// fiber.New installs DefaultErrorHandler when the field is left unset.
		return true
	}
	return reflect.ValueOf(handler).Pointer() == reflect.ValueOf(fiber.DefaultErrorHandler).Pointer()
}

func statusMessage(nextErr error) string {
	if nextErr != nil {
		return nextErr.Error()
	}
	return ""
}

// cloneMethod detaches the request method from Fiber's pooled request buffer.
// Known methods are returned as compile-time literals; anything else is cloned
// because Ctx strings alias fasthttp buffers when Immutable is false.
func cloneMethod(method string) string {
	switch method {
	case fiber.MethodConnect:
		return fiber.MethodConnect
	case fiber.MethodDelete:
		return fiber.MethodDelete
	case fiber.MethodGet:
		return fiber.MethodGet
	case fiber.MethodHead:
		return fiber.MethodHead
	case fiber.MethodOptions:
		return fiber.MethodOptions
	case fiber.MethodPatch:
		return fiber.MethodPatch
	case fiber.MethodPost:
		return fiber.MethodPost
	case fiber.MethodPut:
		return fiber.MethodPut
	case fiber.MethodTrace:
		return fiber.MethodTrace
	default:
		return strings.Clone(method)
	}
}

// cloneScheme detaches the URL scheme from the pooled request buffer unless it
// is one of the two constant schemes.
func cloneScheme(scheme string) string {
	switch scheme {
	case schemeHTTP:
		return schemeHTTP
	case schemeHTTPS:
		return schemeHTTPS
	default:
		return strings.Clone(scheme)
	}
}

var _ propagation.TextMapCarrier = headerCarrier{}
