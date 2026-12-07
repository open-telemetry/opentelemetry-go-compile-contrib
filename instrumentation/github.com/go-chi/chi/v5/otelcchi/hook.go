// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"sync"

	"github.com/go-chi/chi/v5"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// activeRoutes tracks per-request routing state across mounted chi subrouters
// using the active *chi.Context pointer as key, which chi borrows from a pool
// for the duration of the root Mux.ServeHTTP call.
//
//nolint:gochecknoglobals // shared across nested (*Mux).routeHTTP hook invocations
var activeRoutes sync.Map

type routeState struct {
	rootReq     *http.Request
	prevPattern string
	resolved    bool
}

type routeHookData struct {
	rctx    *chi.Context
	req     *http.Request
	state   *routeState
	prevLen int
	isRoot  bool
}

// BeforeRouteHTTP runs before (*Mux).routeHTTP. It records the routing pattern
// stack depth before this router searches its radix tree so AfterRouteHTTP can
// tell whether this router matched a route or delegating subrouters returned
// 404/405.
func BeforeRouteHTTP(ictx hook.HookContext, _ *chi.Mux, _ http.ResponseWriter, r *http.Request) {
	// A request served during package initialization is skipped. See runtime.Ready.
	if !runtime.Ready() || !(chiEnabler{}).Enable() {
		return
	}
	if r == nil {
		return
	}
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return
	}

	var state *routeState
	isRoot := false
	if v, loaded := activeRoutes.Load(rctx); loaded {
		state, _ = v.(*routeState)
	}
	if state == nil {
		candidate := &routeState{rootReq: r, prevPattern: r.Pattern}
		if actual, loaded := activeRoutes.LoadOrStore(rctx, candidate); loaded {
			state, _ = actual.(*routeState)
		} else {
			state = candidate
			isRoot = true
		}
	}
	if state == nil {
		return
	}

	ictx.SetData(&routeHookData{
		rctx:    rctx,
		req:     r,
		state:   state,
		prevLen: len(rctx.RoutePatterns),
		isRoot:  isRoot,
	})
}

// AfterRouteHTTP runs after (*Mux).routeHTTP returns. When a route matched, it
// renames the enclosing net/http server span to "<METHOD> <route>" and sets
// the http.route attribute. Unmatched 404/405 responses (including inside
// mounted subrouters) leave the span untouched.
func AfterRouteHTTP(ictx hook.HookContext) {
	data, ok := ictx.GetData().(*routeHookData)
	if !ok || data == nil || data.state == nil || data.rctx == nil || data.req == nil {
		return
	}
	if data.isRoot {
		defer activeRoutes.Delete(data.rctx)
	}
	if data.state.resolved {
		return
	}
	data.state.resolved = true

	if len(data.rctx.RoutePatterns) <= data.prevLen {
		restorePattern(data)
		return
	}

	route := data.rctx.RoutePattern()
	if route == "" {
		restorePattern(data)
		return
	}

	if data.state.rootReq != nil && data.req.Pattern != "" {
		data.state.rootReq.Pattern = route
	}

	span := trace.SpanFromContext(data.req.Context())
	if !span.IsRecording() {
		return
	}

	span.SetName(httpsemconv.HTTPServerSpanName(data.req.Method, route))
	span.SetAttributes(semconv.HTTPRoute(route))
	runtime.Logger().DebugContext(data.req.Context(), "chi route resolved", "route", route)
}

func restorePattern(data *routeHookData) {
	data.req.Pattern = data.state.prevPattern
	if data.state.rootReq != nil {
		data.state.rootReq.Pattern = data.state.prevPattern
	}
}
