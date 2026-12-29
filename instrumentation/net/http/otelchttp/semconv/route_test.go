// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServerRouteHolder(t *testing.T) {
	// Missing or nil context returns false / no-ops safely.
	route, ok := ServerRoute(context.TODO())
	assert.False(t, ok)
	assert.Empty(t, route)
	//nolint:staticcheck // intentionally testing nil context safety
	route, ok = ServerRoute(nil)
	assert.False(t, ok)
	assert.Empty(t, route)

	//nolint:staticcheck // intentionally testing nil context safety
	SetServerRoute(nil, "/ignored")
	//nolint:staticcheck // intentionally testing nil context safety
	EnterServerRoute(nil)
	//nolint:staticcheck // intentionally testing nil context safety
	LeaveServerRoute(nil)

	// WithServerRoute(nil) falls back to context.Background().
	//nolint:staticcheck // intentionally testing nil context safety
	nilRoot := WithServerRoute(nil)
	SetServerRoute(nilRoot, "/nil-root")
	route, ok = ServerRoute(nilRoot)
	require.True(t, ok)
	assert.Equal(t, "/nil-root", route)

	// Hooks on a context without a holder are no-ops.
	EnterServerRoute(context.Background())
	SetServerRoute(context.Background(), "/ignored")
	LeaveServerRoute(context.Background())

	ctx := WithServerRoute(context.Background())
	route, ok = ServerRoute(ctx)
	assert.False(t, ok)
	assert.Empty(t, route)

	// Empty routes are ignored so an unmatched inner router does not lock out an outer match.
	SetServerRoute(ctx, "")
	route, ok = ServerRoute(ctx)
	assert.False(t, ok)
	assert.Empty(t, route)

	// Extra LeaveServerRoute calls do not push depth negative.
	LeaveServerRoute(ctx)

	// Post-order routers (inner unwinds before outer): deeper inner route wins
	// and survives shallow request copies.
	req := httptest.NewRequest(http.MethodGet, "/mw/orders/9", nil).WithContext(ctx)
	type ctxKey struct{}
	copied := req.WithContext(context.WithValue(req.Context(), ctxKey{}, "val"))

	EnterServerRoute(req.Context())
	EnterServerRoute(copied.Context())
	SetServerRoute(copied.Context(), "/mw/orders/{id}")
	LeaveServerRoute(copied.Context())
	SetServerRoute(req.Context(), "/mw/")
	LeaveServerRoute(req.Context())

	route, ok = ServerRoute(req.Context())
	require.True(t, ok)
	assert.Equal(t, "/mw/orders/{id}", route)

	// Pre-order outer router (e.g. gin, echo, gorilla) sets route before child
	// handler runs: a deeper inner router (e.g. ServeMux) still overrides it.
	preCtx := WithServerRoute(context.Background())
	EnterServerRoute(preCtx)
	SetServerRoute(preCtx, "/proxy/*path")
	EnterServerRoute(preCtx)
	SetServerRoute(preCtx, "/proxy/orders/{id}")
	LeaveServerRoute(preCtx)
	LeaveServerRoute(preCtx)

	route, ok = ServerRoute(preCtx)
	require.True(t, ok)
	assert.Equal(t, "/proxy/orders/{id}", route)

	// Unmatched deeper inner router preserves the pre-order outer route.
	unmatchedInnerCtx := WithServerRoute(context.Background())
	EnterServerRoute(unmatchedInnerCtx)
	SetServerRoute(unmatchedInnerCtx, "/proxy/*path")
	EnterServerRoute(unmatchedInnerCtx)
	SetServerRoute(unmatchedInnerCtx, "")
	LeaveServerRoute(unmatchedInnerCtx)
	LeaveServerRoute(unmatchedInnerCtx)

	route, ok = ServerRoute(unmatchedInnerCtx)
	require.True(t, ok)
	assert.Equal(t, "/proxy/*path", route)

	// A new WithServerRoute allocates an independent holder.
	inner := WithServerRoute(ctx)
	SetServerRoute(inner, "/inner")
	route, ok = ServerRoute(inner)
	require.True(t, ok)
	assert.Equal(t, "/inner", route)
	route, ok = ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/mw/orders/{id}", route)
}
