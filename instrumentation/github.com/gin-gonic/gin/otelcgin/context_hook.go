// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// routeSetKey is stored on the gin.Context to prevent repeated span updates
// when multiple middleware layers call c.Next(). The key is reserved by this
// package; user middleware must not set or read it.
const (
	routeSetKey  = "otel.gin.route.set"
	nextDepthKey = "otel.gin.next.depth"
)

// enabledDataKey stores BeforeNext's enabler.Enable() result on the hook
// context so AfterNext can reuse it instead of re-reading it. BeforeNext and
// AfterNext share one hook context per (*gin.Context).Next call, so this
// keeps the pair's gating decision consistent even if the environment
// variable changes while the call is in flight.
const enabledDataKey = "otel.gin.enabled"

// BeforeNext runs before (*gin.Context).Next. By the time Next is called,
// gin's router has already matched the request to a route and populated
// c.FullPath(). We use this to update the span name from the initial
// "METHOD" to "METHOD /route/pattern" and record the http.route attribute.
func BeforeNext(ictx hook.HookContext, c *gin.Context) {
	// Next is called once per middleware in the chain, so this runs several
	// times per request. Keep the disabled path free of logging. A request
	// served during package initialization is skipped. See runtime.Ready.
	enabled := runtime.Ready() && enabler.Enable()
	ictx.SetKeyData(enabledDataKey, enabled)
	if !enabled {
		return
	}

	if c == nil || c.Request == nil {
		return
	}

	depth := 1
	if d, exists := c.Get(nextDepthKey); exists {
		if existing, ok := d.(int); ok {
			depth = existing + 1
		}
	}
	c.Set(nextDepthKey, depth)
	if depth == 1 {
		httpsemconv.EnterServerRoute(c.Request.Context())
	}

	route := c.FullPath()
	if route == "" {
		// No route matched (e.g. 404). Leave the span name as the method only.
		return
	}

	// c.Next() is called by each middleware in the chain, so this hook fires
	// multiple times per request. Only the first call needs to update the span.
	if _, already := c.Get(routeSetKey); already {
		return
	}

	httpsemconv.SetServerRoute(c.Request.Context(), route)

	span := trace.SpanFromContext(c.Request.Context())
	if !span.IsRecording() {
		return
	}

	// Set the gate only after confirming we have a recording span to update.
	// Otherwise a non-recording first call would burn the gate and block a
	// later recording span on the same request from being enriched.
	c.Set(routeSetKey, struct{}{})

	span.SetName(httpsemconv.HTTPServerSpanName(c.Request.Method, route))
	span.SetAttributes(semconv.HTTPRouteKey.String(route))

	logger.Debug("gin route resolved", "route", route)
}

// AfterNext runs after (*gin.Context).Next returns. It records any errors
// accumulated via c.Error() during request handling, unless the response is
// 4xx.
func AfterNext(ictx hook.HookContext) {
	// Reuse BeforeNext's gating decision so this pair stays balanced against
	// nextDepthKey even if the environment variable changes mid-call.
	enabled, _ := ictx.GetKeyData(enabledDataKey).(bool)
	if !enabled {
		return
	}

	c, ok := ictx.GetParam(0).(*gin.Context)
	if !ok || c == nil || c.Request == nil {
		return
	}

	d, _ := c.Get(nextDepthKey)
	depth, _ := d.(int)
	depth--
	c.Set(nextDepthKey, depth)

	if depth > 0 {
		return
	}
	if depth == 0 {
		defer httpsemconv.LeaveServerRoute(c.Request.Context())
	}

	if len(c.Errors) == 0 {
		return
	}

	// A 4xx response is a client error. The HTTP semantic conventions require
	// the server span status to stay unset for it, so errors recorded on a 4xx
	// response are not reported as a server failure. This matches the Echo
	// instrumentation, which skips 4xx the same way.
	if status := c.Writer.Status(); status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return
	}

	// The net/http server hook adds error.type to the request metrics, which
	// are recorded whether or not the span is sampled.
	errorType := semconv.ErrorType(c.Errors.Last().Err)
	httpsemconv.SetServerErrorType(c.Request.Context(), errorType.Value.AsString())

	span := trace.SpanFromContext(c.Request.Context())
	if !span.IsRecording() {
		return
	}

	span.SetStatus(codes.Error, c.Errors.String())
	for _, e := range c.Errors {
		span.RecordError(e.Err)
	}
	// A failed request needs error.type. The net/http server hook sets it
	// only for a 5xx response, later, so it replaces this value then. Use the
	// type of the last error, the one gin treats as the request's error.
	span.SetAttributes(errorType)
}
