// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"context"
	"sync"
)

type routeHolderKey struct{}

// routeHolder records the deepest HTTP route template resolved for a request.
// Stored by pointer in the request context by otelchttp/server so shallow
// copies created by middleware (r.WithContext, http.StripPrefix) share the same
// state and an enclosing router cannot overwrite a route resolved deeper in
// the handler chain.
type routeHolder struct {
	mu         sync.Mutex
	route      string
	depth      int
	routeDepth int
	resolved   bool
	// errorType is the error.type an inner router set on the server span for
	// a request that failed without a 5xx response.
	errorType string
}

func serverRouteHolder(ctx context.Context) *routeHolder {
	if ctx == nil {
		return nil
	}
	h, _ := ctx.Value(routeHolderKey{}).(*routeHolder)
	return h
}

// WithServerRoute returns a context carrying a fresh route holder for a server
// request. It should be called once per request when the server span starts.
func WithServerRoute(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, routeHolderKey{}, &routeHolder{})
}

// EnterServerRoute increments the active router nesting depth on ctx's route
// holder. Callers must pair it with LeaveServerRoute when the router finishes.
func EnterServerRoute(ctx context.Context) {
	h := serverRouteHolder(ctx)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.depth++
}

// LeaveServerRoute decrements the active router nesting depth on ctx's route
// holder.
func LeaveServerRoute(ctx context.Context) {
	h := serverRouteHolder(ctx)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.depth > 0 {
		h.depth--
	}
}

// SetServerRoute records the resolved HTTP route template on the request
// context's route holder if one is present and no deeper route has been
// recorded yet.
func SetServerRoute(ctx context.Context, route string) {
	if route == "" {
		return
	}
	h := serverRouteHolder(ctx)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.resolved || h.depth > h.routeDepth {
		h.route = route
		h.routeDepth = h.depth
		h.resolved = true
	}
}

// ServerRoute returns the HTTP route template recorded on ctx, if any.
func ServerRoute(ctx context.Context) (string, bool) {
	h := serverRouteHolder(ctx)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.route, h.resolved
}

// SetServerErrorType records the error.type an inner router (such as Gin or
// Echo) set on the server span, so the server hook can add it to the request
// metrics too. The last value recorded wins.
func SetServerErrorType(ctx context.Context, errorType string) {
	if errorType == "" {
		return
	}
	h := serverRouteHolder(ctx)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.errorType = errorType
}

// ServerErrorType returns the error.type recorded on ctx, if any.
func ServerErrorType(ctx context.Context) (string, bool) {
	h := serverRouteHolder(ctx)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.errorType, h.errorType != ""
}
