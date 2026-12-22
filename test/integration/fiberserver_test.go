// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

type fiberRequestOpts struct {
	body    string
	headers map[string]string
}

func startFiberServer(t *testing.T) (*testutil.TestFixture, int) {
	t.Helper()
	fixture := testutil.NewTestFixture(t)
	port := testutil.FreePort(t)
	fixture.Start("fiberserver", fmt.Sprintf("-port=%d", port))
	testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))
	return fixture, port
}

func doFiberRequest(t *testing.T, port int, method, path string, opts fiberRequestOpts) int {
	t.Helper()
	url := fmt.Sprintf("http://127.0.0.1:%d%s", port, path)
	var bodyReader io.Reader
	if opts.body != "" {
		bodyReader = strings.NewReader(opts.body)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, url, bodyReader)
	require.NoError(t, err)
	for key, value := range opts.headers {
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

	f, port := startFiberServer(t)

	expectedSpans := 0
	waitNextSpan := func() {
		expectedSpans++
		f.WaitForSpans(expectedSpans)
	}

	do := func(t *testing.T, method, path string, opts ...fiberRequestOpts) int {
		t.Helper()
		var reqOpts fiberRequestOpts
		if len(opts) > 0 {
			reqOpts = opts[0]
		}
		return doFiberRequest(t, port, method, path, reqOpts)
	}

	// requireSemconv checks the standard HTTP server contract for a request
	// served over the fixture's real TCP listener, plus the network peer
	// attributes a real connection provides.
	requireSemconv := func(t *testing.T, span ptrace.Span, method, urlPath string, status int) {
		t.Helper()
		testutil.RequireHTTPServerSemconv(
			t,
			span,
			method,
			urlPath,
			"http",
			int64(status),
			int64(port),
			"127.0.0.1",
			"Go-http-client/1.1",
			"1.1",
			"127.0.0.1",
		)
		// The client connects over loopback TCP, so the peer is a real address
		// with a positive port rather than a 0.0.0.0:0 placeholder.
		testutil.RequireAttribute(t, span, string(semconv.NetworkPeerAddressKey), "127.0.0.1")
		peerPort, ok := testutil.Attrs(span)[string(semconv.NetworkPeerPortKey)].(int64)
		require.True(t, ok, "network.peer.port must be an integer attribute")
		require.Positive(t, peerPort)
		// HTTP is the default protocol name, so it is omitted.
		testutil.RequireNoAttribute(t, span, string(semconv.NetworkProtocolNameKey))
	}

	// Every route in fiberserver sits behind a global passthrough app.Use
	// middleware, so each request traverses the (*Ctx).Next re-entry path.
	t.Run("ok", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(t, http.MethodGet, "/hello/world"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /hello/:name"),
			testutil.HasAttribute("url.path", "/hello/world"))
		requireSemconv(t, span, http.MethodGet, "/hello/world", http.StatusOK)
		require.False(t, span.TraceID().IsEmpty(), "Fiber server span must have a valid TraceID")
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len())
	})

	t.Run("400 keeps route without exception", func(t *testing.T) {
		require.Equal(t, http.StatusBadRequest, do(t, http.MethodGet, "/status/400"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /status/:code"),
			testutil.HasAttribute("url.path", "/status/400"))
		requireSemconv(t, span, http.MethodGet, "/status/400", http.StatusBadRequest)
		testutil.RequireAttribute(t, span, "http.route", "/status/:code")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "4xx must not record an exception")
	})

	t.Run("404 through middleware omits route", func(t *testing.T) {
		require.Equal(t, http.StatusNotFound, do(t, http.MethodGet, "/missing"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET"))
		requireSemconv(t, span, http.MethodGet, "/missing", http.StatusNotFound)
		testutil.RequireNoAttribute(t, span, "http.route")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "404 must not record an exception")
	})

	t.Run("405 through middleware omits route", func(t *testing.T) {
		require.Equal(t, http.StatusMethodNotAllowed, do(t, http.MethodPost, "/hello/world"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("POST"))
		requireSemconv(t, span, http.MethodPost, "/hello/world", http.StatusMethodNotAllowed)
		testutil.RequireNoAttribute(t, span, "http.route")
		testutil.RequireNoAttribute(t, span, "error.type")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len(), "405 must not record an exception")
	})

	// The handler returns an error, so the status comes from AfterNext reading
	// the returned error, not from the response.
	t.Run("handler error is 500", func(t *testing.T) {
		require.Equal(t, http.StatusInternalServerError, do(t, http.MethodGet, "/fail"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET /fail"))
		requireSemconv(t, span, http.MethodGet, "/fail", http.StatusInternalServerError)
		testutil.RequireAttribute(t, span, "http.route", "/fail")
		testutil.RequireAttribute(t, span, "error.type", "500")
		testutil.RequireNoAttribute(t, span, "http.response.body.size")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, 1, span.Events().Len(), "the handler error must be recorded")
	})

	t.Run("recovered panic keeps route", func(t *testing.T) {
		require.Equal(t, http.StatusInternalServerError, do(t, http.MethodGet, "/panic"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("GET /panic"))
		requireSemconv(t, span, http.MethodGet, "/panic", http.StatusInternalServerError)
		testutil.RequireAttribute(t, span, "http.route", "/panic")
		testutil.RequireAttribute(t, span, "error.type", "500")
		testutil.RequireNoAttribute(t, span, "http.response.body.size")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, 1, span.Events().Len(), "the recovered panic error must be recorded")
	})

	t.Run("explicit 503 sets error.type without exception", func(t *testing.T) {
		require.Equal(t, http.StatusServiceUnavailable, do(t, http.MethodGet, "/status/503"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /status/:code"),
			testutil.HasAttribute("url.path", "/status/503"))
		requireSemconv(t, span, http.MethodGet, "/status/503", http.StatusServiceUnavailable)
		testutil.RequireAttribute(t, span, "http.route", "/status/:code")
		testutil.RequireAttribute(t, span, "error.type", "503")
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Zero(t, span.Events().Len(), "an explicit status has no Go error to record")
	})

	t.Run("post echo records body sizes", func(t *testing.T) {
		const echoBody = "hello fiber"
		require.Equal(t, http.StatusOK, do(t, http.MethodPost, "/echo", fiberRequestOpts{body: echoBody}))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer, testutil.HasName("POST /echo"))
		requireSemconv(t, span, http.MethodPost, "/echo", http.StatusOK)
		testutil.RequireAttribute(t, span, "http.request.body.size", int64(len(echoBody)))
		testutil.RequireAttribute(t, span, "http.response.body.size", int64(len(echoBody)))
	})

	t.Run("sensitive query parameters are redacted", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(t, http.MethodGet, "/hello/query?ok=1&sig=secret"))
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /hello/:name"),
			testutil.HasAttribute("url.path", "/hello/query"))
		requireSemconv(t, span, http.MethodGet, "/hello/query", http.StatusOK)
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		testutil.RequireAttribute(t, span, "url.query", "ok=1&sig=REDACTED")
		require.Equal(t, ptrace.StatusCodeUnset, span.Status().Code())
		require.Zero(t, span.Events().Len())
	})

	// A fresh collector proves the exporter request produced no span at all:
	// the only span it receives is the one from the normal request that follows.
	t.Run("OTel exporter request skipped", func(t *testing.T) {
		exporterFixture, exporterPort := startFiberServer(t)

		status := doFiberRequest(t, exporterPort, http.MethodGet, "/hello/exporter", fiberRequestOpts{
			headers: map[string]string{"User-Agent": "OTel OTLP Exporter Go/1.47.0"},
		})
		require.Equal(t, http.StatusOK, status)

		status = doFiberRequest(t, exporterPort, http.MethodGet, "/hello/client", fiberRequestOpts{})
		require.Equal(t, http.StatusOK, status)

		exporterFixture.WaitForSpans(1)
		span := exporterFixture.RequireSingleSpan()
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		testutil.RequireAttribute(t, span, "url.path", "/hello/client")
	})

	t.Run("incoming traceparent and tracestate are continued", func(t *testing.T) {
		const (
			traceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
			spanID     = "0102030405060708"
			traceState = "rojo=00f067aa0ba902b7,congo=t61rcWkgMzE"
		)

		status := do(t, http.MethodGet, "/hello/caller", fiberRequestOpts{
			headers: map[string]string{
				"Traceparent": "00-" + traceID + "-" + spanID + "-01",
				"Tracestate":  traceState,
			},
		})
		require.Equal(t, http.StatusOK, status)
		waitNextSpan()

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			testutil.HasName("GET /hello/:name"),
			testutil.HasAttribute("url.path", "/hello/caller"))
		requireSemconv(t, span, http.MethodGet, "/hello/caller", http.StatusOK)
		testutil.RequireAttribute(t, span, "http.route", "/hello/:name")
		require.Equal(t, traceID, span.TraceID().String(), "the span must join the caller's trace")
		require.Equal(t, spanID, span.ParentSpanID().String(), "the span's parent must be the caller's span")
		require.Equal(t, traceState, span.TraceState().AsRaw(), "the span must preserve the caller's tracestate")
	})

	f.RequireTraceCount(expectedSpans)
	f.RequireSpansPerTrace(1)
}
