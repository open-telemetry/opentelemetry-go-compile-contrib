// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"context"
	"sync"
)

type routeHolderKey struct{}

// routeHolder records the innermost HTTP route template resolved for a request.
// Stored by pointer in the request context by otelchttp/server so shallow
// copies created by middleware (r.WithContext, http.StripPrefix) share the same
// state and an outer ServeMux cannot overwrite a route resolved deeper in the
// handler chain.
type routeHolder struct {
	mu       sync.Mutex
	route    string
	resolved bool
}

// WithServerRoute returns a context carrying a fresh route holder for a server
// request. It should be called once per request when the server span starts.
func WithServerRoute(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, routeHolderKey{}, &routeHolder{})
}

// SetServerRoute records the resolved HTTP route template on the request
// context's route holder if one is present and no route has been recorded yet.
// Nested routers resolve their route before any enclosing ServeMux finishes,
// so the first non-empty route wins.
func SetServerRoute(ctx context.Context, route string) {
	if ctx == nil || route == "" {
		return
	}
	h, _ := ctx.Value(routeHolderKey{}).(*routeHolder)
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.resolved {
		return
	}
	h.route = route
	h.resolved = true
}

// ServerRoute returns the HTTP route template recorded on ctx, if any.
func ServerRoute(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	h, _ := ctx.Value(routeHolderKey{}).(*routeHolder)
	if h == nil {
		return "", false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.route, h.resolved
}
