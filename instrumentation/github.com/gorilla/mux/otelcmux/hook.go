// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"sync"

	"github.com/gorilla/mux"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// activeMatches tracks the active routing state across nested (*mux.Router).Match
// calls for a given *mux.RouteMatch pointer so subrouter Match invocations do
// not prematurely enrich the span and custom subrouter MethodNotAllowedHandler
// mismatches (whose MatchErr is cleared by the parent Route) are detected.
//
//nolint:gochecknoglobals // shared across nested (*Router).Match hook invocations
var activeMatches sync.Map

type matchState struct {
	matchFailed bool
}

type matchHookData struct {
	req    *http.Request
	match  *mux.RouteMatch
	state  *matchState
	isRoot bool
}

// BeforeServeHTTP runs before (*Router).ServeHTTP and enters a routing scope on
// the request context so deeper nested routers take precedence over Gorilla
// Mux's outer route.
func BeforeServeHTTP(ictx hook.HookContext, _ *mux.Router, _ http.ResponseWriter, req *http.Request) {
	if !runtime.Ready() || !(muxEnabler{}).Enable() || ictx == nil || req == nil {
		return
	}
	ictx.SetData(req)
	httpsemconv.EnterServerRoute(req.Context())
}

// AfterServeHTTP runs after (*Router).ServeHTTP and exits the routing scope
// entered by BeforeServeHTTP.
func AfterServeHTTP(ictx hook.HookContext) {
	if !runtime.Ready() || ictx == nil {
		return
	}
	if req, ok := ictx.GetData().(*http.Request); ok && req != nil {
		httpsemconv.LeaveServerRoute(req.Context())
	}
}

// BeforeMatch runs before (*mux.Router).Match. It checks the runtime enabler
// once for the Match call and claims root ownership of the *mux.RouteMatch so
// AfterMatch enriches the enclosing net/http server span once routing completes.
func BeforeMatch(ictx hook.HookContext, _ *mux.Router, req *http.Request, match *mux.RouteMatch) {
	if ictx == nil {
		return
	}

	// A request served during package initialization is skipped. See runtime.Ready.
	if !runtime.Ready() || !(muxEnabler{}).Enable() {
		return
	}
	if req == nil || match == nil {
		return
	}

	var state *matchState
	isRoot := false
	if v, loaded := activeMatches.Load(match); loaded {
		state, _ = v.(*matchState)
	}
	if state == nil {
		candidate := &matchState{}
		if actual, loaded := activeMatches.LoadOrStore(match, candidate); loaded {
			state, _ = actual.(*matchState)
		} else {
			state = candidate
			isRoot = true
		}
	}
	if state == nil {
		return
	}

	ictx.SetData(&matchHookData{
		req:    req,
		match:  match,
		state:  state,
		isRoot: isRoot,
	})
}

// AfterMatch runs after (*mux.Router).Match returns. When the outermost Match
// call succeeded without a match error and the matched route defines a path
// template, it renames the enclosing net/http server span to "<METHOD> <route>"
// and sets the http.route attribute.
func AfterMatch(ictx hook.HookContext, matched bool) {
	if ictx == nil {
		return
	}

	data, ok := ictx.GetData().(*matchHookData)
	if !ok || data == nil || data.state == nil || data.req == nil || data.match == nil {
		return
	}
	if data.isRoot {
		defer activeMatches.Delete(data.match)
	}

	// A subrouter with a custom NotFoundHandler or MethodNotAllowedHandler returns
	// matched=true with MatchErr set; the parent Route.Match then clears
	// ErrMethodMismatch and assigns itself (a prefix route with nil handler) to
	// match.Route. Record the failure before the parent clears it.
	if !data.isRoot {
		if matched && data.match.MatchErr != nil {
			data.state.matchFailed = true
		}
		return
	}

	if !matched || data.match.MatchErr != nil || data.match.Route == nil {
		return
	}
	if data.state.matchFailed && data.match.Route.GetHandler() == nil {
		return
	}

	route, err := data.match.Route.GetPathTemplate()
	if err != nil || route == "" {
		return
	}

	httpsemconv.SetServerRoute(data.req.Context(), route)

	span := trace.SpanFromContext(data.req.Context())
	if !span.IsRecording() {
		return
	}

	span.SetName(httpsemconv.HTTPServerSpanName(data.req.Method, route))
	span.SetAttributes(semconv.HTTPRoute(route))
	runtime.Logger().DebugContext(data.req.Context(), "mux route resolved", "route", route)
}
