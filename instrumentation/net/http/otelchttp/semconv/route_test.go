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
	route, ok := ServerRoute(t.Context())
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
	EnterServerRoute(t.Context())
	SetServerRoute(t.Context(), "/ignored")
	LeaveServerRoute(t.Context())

	ctx := WithServerRoute(t.Context())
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
	preCtx := WithServerRoute(t.Context())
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
	unmatchedInnerCtx := WithServerRoute(t.Context())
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

func TestServerErrorType(t *testing.T) {
	t.Run("no holder", func(t *testing.T) {
		SetServerErrorType(context.Background(), "*errors.errorString")
		_, ok := ServerErrorType(context.Background())
		assert.False(t, ok)
	})

	t.Run("nothing recorded", func(t *testing.T) {
		_, ok := ServerErrorType(WithServerRoute(context.Background()))
		assert.False(t, ok)
	})

	t.Run("empty value is ignored", func(t *testing.T) {
		ctx := WithServerRoute(context.Background())
		SetServerErrorType(ctx, "")
		_, ok := ServerErrorType(ctx)
		assert.False(t, ok)
	})

	t.Run("last value wins and request copies share it", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(WithServerRoute(req.Context()))
		type key struct{}
		inner := req.WithContext(context.WithValue(req.Context(), key{}, "v"))

		SetServerErrorType(inner.Context(), "*errors.errorString")
		SetServerErrorType(inner.Context(), "*fmt.wrapError")

		got, ok := ServerErrorType(req.Context())
		require.True(t, ok)
		assert.Equal(t, "*fmt.wrapError", got)
	})
}
