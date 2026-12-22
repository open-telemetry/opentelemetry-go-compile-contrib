// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func doFiberRequest(t *testing.T, port int, method, path string, headers map[string]string) int {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	require.NoError(t, err)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	return resp.StatusCode
}

func TestFiberServer(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "fiberserver", "go", "build", "-a")

	f := testutil.NewTestFixture(t)
	port := testutil.FreePort(t)
	f.Start("fiberserver", fmt.Sprintf("-port=%d", port))
	testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

	expectedSpans := 0
	waitNextSpan := func() {
		expectedSpans++
		f.WaitForSpans(expectedSpans)
	}

	do := func(t *testing.T, method, path string, headers map[string]string) int {
		t.Helper()
		return doFiberRequest(t, port, method, path, headers)
	}

	requireBaseAttrs := func(t *testing.T, span ptrace.Span, method, urlPath string, status int) {
		t.Helper()
		testutil.RequireAttribute(t, span, "http.request.method", method)
		testutil.RequireAttribute(t, span, "url.path", urlPath)
		testutil.RequireAttribute(t, span, "url.scheme", "http")
		testutil.RequireAttribute(t, span, "server.address", "127.0.0.1")
		testutil.RequireAttribute(t, span, "server.port", int64(port))
		testutil.RequireAttribute(t, span, "user_agent.original", "Go-http-client/1.1")
		testutil.RequireAttribute(t, span, "client.address", "127.0.0.1")
		testutil.RequireAttribute(t, span, "http.response.status_code", int64(status))
	}

	// Every route in fiberserver sits behind a global passthrough app.Use
	// middleware, so each request traverses the (*Ctx).Next re-entry path.
	t.Run("ok", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(t, http.MethodGet, "/hello/world", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /hello/:name"),
			testutil.HasAttribute("url.path", "/hello/world"))
		requireBaseAttrs(t, span, http.MethodGet, "/hello/world", http.StatusOK)
		require.False(t, span.TraceID().IsEmpty(), "Fiber server span must have a valid TraceID")
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len())
	})

	t.Run("400 keeps route without exception", func(t *testing.T) {
		require.Equal(t, http.StatusBadRequest, do(t, http.MethodGet, "/status/400", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /status/:code"),
			testutil.HasAttribute("url.path", "/status/400"))
		requireBaseAttrs(t, span, http.MethodGet, "/status/400", http.StatusBadRequest)
		testutil.RequireAttribute(t, span, "http.route", "/status/:code")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "4xx must not record an exception")
	})

	t.Run("404 through middleware omits route", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, do(t, http.MethodGet, "/missing", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET"))
		requireBaseAttrs(t, span, http.MethodGet, "/missing", http.StatusNotFound)
		testutil.RequireNoAttribute(t, span, "http.route")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "404 must not record an exception")
	})

	t.Run("405 through middleware omits route", func(t *testing.T) {
		require.Equal(t, http.StatusMethodNotAllowed, do(t, http.MethodPost, "/hello/world", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("POST"))
		requireBaseAttrs(t, span, http.MethodPost, "/hello/world", http.StatusMethodNotAllowed)
		testutil.RequireNoAttribute(t, span, "http.route")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "405 must not record an exception")
	})

	// The handler returns an error, so the status comes from AfterNext reading
	// the returned error, not from the response.
	t.Run("handler error is 500", func(t *testing.T) {
		require.Equal(t, http.StatusInternalServerError, do(t, http.MethodGet, "/fail", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET /fail"))
		requireBaseAttrs(t, span, http.MethodGet, "/fail", http.StatusInternalServerError)
		testutil.RequireAttribute(t, span, "http.route", "/fail")
		testutil.RequireAttribute(t, span, "error.type", "500")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, 1, span.Events().Len(), "the handler error must be recorded")
	})

	t.Run("recovered panic keeps route", func(t *testing.T) {
		require.Equal(t, http.StatusInternalServerError, do(t, http.MethodGet, "/panic", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET /panic"))
		requireBaseAttrs(t, span, http.MethodGet, "/panic", http.StatusInternalServerError)
		testutil.RequireAttribute(t, span, "http.route", "/panic")
		testutil.RequireAttribute(t, span, "error.type", "500")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, 1, span.Events().Len(), "the recovered panic error must be recorded")
	})

	t.Run("explicit 503 sets error.type without exception", func(t *testing.T) {
		require.Equal(t, http.StatusServiceUnavailable, do(t, http.MethodGet, "/status/503", nil))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /status/:code"),
			testutil.HasAttribute("url.path", "/status/503"))
		requireBaseAttrs(t, span, http.MethodGet, "/status/503", http.StatusServiceUnavailable)
		testutil.RequireAttribute(t, span, "http.route", "/status/:code")
		testutil.RequireAttribute(t, span, "error.type", "503")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Zero(t, span.Events().Len(), "an explicit status has no Go error to record")
	})

	t.Run("incoming traceparent and tracestate are continued", func(t *testing.T) {
		const (
			traceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
			spanID     = "0102030405060708"
			traceState = "rojo=00f067aa0ba902b7,congo=t61rcWkgMzE"
		)

		status := do(t, http.MethodGet, "/hello/caller", map[string]string{
			"Traceparent": "00-" + traceID + "-" + spanID + "-01",
			"Tracestate":  traceState,
		})
		require.Equal(t, http.StatusOK, status)
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /hello/:name"),
			testutil.HasAttribute("url.path", "/hello/caller"))
		requireBaseAttrs(t, span, http.MethodGet, "/hello/caller", http.StatusOK)
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		require.Equal(t, traceID, span.TraceID().String(), "the span must join the caller's trace")
		require.Equal(t, spanID, span.ParentSpanID().String(), "the span's parent must be the caller's span")
		require.Equal(t, traceState, span.TraceState().AsRaw(), "the span must preserve the caller's tracestate")
	})

	f.RequireTraceCount(expectedSpans)
	f.RequireSpansPerTrace(1)
}
