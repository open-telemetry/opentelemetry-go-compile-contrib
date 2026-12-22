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
	// Missing or nil context returns false.
	route, ok := ServerRoute(context.TODO())
	assert.False(t, ok)
	assert.Empty(t, route)
	//nolint:staticcheck // intentionally testing nil context safety
	route, ok = ServerRoute(nil)
	assert.False(t, ok)
	assert.Empty(t, route)

	// SetServerRoute on a context without a holder is a no-op.
	SetServerRoute(context.Background(), "/ignored")

	ctx := WithServerRoute(context.Background())
	route, ok = ServerRoute(ctx)
	assert.False(t, ok)
	assert.Empty(t, route)

	// Empty routes are ignored so an unmatched inner router does not lock out an outer match.
	SetServerRoute(ctx, "")
	route, ok = ServerRoute(ctx)
	assert.False(t, ok)
	assert.Empty(t, route)

	// First non-empty route wins and survives shallow request copies.
	req := httptest.NewRequest(http.MethodGet, "/mw/orders/9", nil).WithContext(ctx)
	type ctxKey struct{}
	copied := req.WithContext(context.WithValue(req.Context(), ctxKey{}, "val"))

	SetServerRoute(copied.Context(), "/mw/orders/{id}")
	SetServerRoute(req.Context(), "/mw/")

	route, ok = ServerRoute(req.Context())
	require.True(t, ok)
	assert.Equal(t, "/mw/orders/{id}", route)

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
