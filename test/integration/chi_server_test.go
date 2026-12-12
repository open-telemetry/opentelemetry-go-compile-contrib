// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestChiServer(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "chiserver", "go", "build", "-a")

	testCases := []struct {
		name       string
		method     string
		path       string
		wantStatus int
		assertSpan func(t *testing.T, span ptrace.Span)
	}{
		{
			name:       "matched route is enriched with http.route",
			method:     http.MethodGet,
			path:       "/hello/OpenTelemetry",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /hello/{name}", span.Name(),
					"span name must be route pattern, not literal URL")

				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/hello/{name}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPRequestMethodKey), "GET")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(200))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/hello/OpenTelemetry")
			},
		},
		{
			name:       "group route is enriched with http.route",
			method:     http.MethodGet,
			path:       "/group/alpha",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /group/{item}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/group/{item}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(200))
			},
		},
		{
			name:       "mounted subrouter route is enriched with full http.route",
			method:     http.MethodGet,
			path:       "/api/users/42",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /api/users/{id}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/api/users/{id}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(200))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/api/users/42")
			},
		},
		{
			name:       "5xx response carries error.type",
			method:     http.MethodGet,
			path:       fmt.Sprintf("/status/%d", http.StatusInternalServerError),
			wantStatus: http.StatusInternalServerError,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /status/{code}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/status/{code}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(500))
				testutil.RequireAttributeExists(t, span, string(semconv.ErrorTypeKey))
			},
		},
		{
			name:       "unmatched root route keeps plain method as span name",
			method:     http.MethodGet,
			path:       "/no-such-route",
			wantStatus: http.StatusNotFound,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET", span.Name(),
					"span name must remain plain method when no chi route matches")

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set when no chi route matches")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(404))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/no-such-route")
			},
		},
		{
			name:       "unmatched subrouter route keeps plain method as span name",
			method:     http.MethodGet,
			path:       "/api/no-such-route",
			wantStatus: http.StatusNotFound,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET", span.Name(),
					"span name must remain plain method when mounted subrouter returns 404")

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set when mounted subrouter returns 404")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(404))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/api/no-such-route")
			},
		},
		{
			name:       "method not allowed on root keeps plain method as span name",
			method:     http.MethodPost,
			path:       "/hello/OpenTelemetry",
			wantStatus: http.StatusMethodNotAllowed,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "POST", span.Name())

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set on 405 method not allowed")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(405))
			},
		},
		{
			name:       "method not allowed on subrouter keeps plain method as span name",
			method:     http.MethodDelete,
			path:       "/api/users/42",
			wantStatus: http.StatusMethodNotAllowed,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "DELETE", span.Name())

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set on subrouter 405 method not allowed")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(405))
			},
		},
		{
			name:       "mounted subrouter with WithContext middleware enriches matched route",
			method:     http.MethodGet,
			path:       "/v2/items/7",
			wantStatus: http.StatusOK,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET /v2/items/{id}", span.Name())
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), "/v2/items/{id}")
				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(200))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/v2/items/7")
			},
		},
		{
			name:       "mounted subrouter with WithContext middleware keeps plain method on 404",
			method:     http.MethodGet,
			path:       "/v2/missing",
			wantStatus: http.StatusNotFound,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "GET", span.Name())

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set on 404 inside subrouter with WithContext middleware")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(404))
				testutil.RequireAttribute(t, span, string(semconv.URLPathKey), "/v2/missing")
			},
		},
		{
			name:       "mounted subrouter with WithContext middleware keeps plain method on 405",
			method:     http.MethodDelete,
			path:       "/v2/items/7",
			wantStatus: http.StatusMethodNotAllowed,
			assertSpan: func(t *testing.T, span ptrace.Span) {
				assert.Equal(t, "DELETE", span.Name())

				_, hasRoute := testutil.Attrs(span)[string(semconv.HTTPRouteKey)]
				assert.False(t, hasRoute,
					"http.route must not be set on 405 inside subrouter with WithContext middleware")

				testutil.RequireAttribute(t, span, string(semconv.HTTPResponseStatusCodeKey), int64(405))
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testutil.NewTestFixture(t)
			port := testutil.FreePort(t)

			f.Start("chiserver", fmt.Sprintf("-port=%d", port))
			testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

			req, err := http.NewRequestWithContext(
				t.Context(),
				tc.method,
				fmt.Sprintf("http://127.0.0.1:%d%s", port, tc.path),
				nil,
			)
			require.NoError(t, err)

			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tc.wantStatus, resp.StatusCode)

			f.WaitForSpans(1)

			f.RequireTraceCount(1)
			f.RequireSpansPerTrace(1)
			span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer)
			tc.assertSpan(t, span)
		})
	}
}
