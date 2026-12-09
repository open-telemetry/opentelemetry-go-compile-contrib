// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

const (
	otelHTTPScope  = "go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	otelcHTTPScope = "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp"
)

// TestHTTPClientWithOtelhttpTransport runs the httpclientcontrib app.
//
// The subtests are serial on purpose: they run the same app directory, and a
// testutil.Build writes one shared output path.
func TestHTTPClientWithOtelhttpTransport(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "httpclientcontrib", "go", "build", "-a")

	t.Run("closed otelhttp response body", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		frontPort := testutil.FreePort(t)
		backPort := testutil.FreePort(t)

		f.Start("httpclientcontrib",
			fmt.Sprintf("-front-port=%d", frontPort),
			fmt.Sprintf("-back-port=%d", backPort))
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", frontPort))
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", backPort))

		url := fmt.Sprintf("http://127.0.0.1:%d/call", frontPort)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		// Front server span, two client spans, and two backend server spans.
		f.WaitForSpans(5)

		td := f.Traces()
		f.RequireTraceCount(1)
		f.RequireSpansPerTrace(5)

		frontServer := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /call"))
		otelhttpClient := requireOneScopedSpan(t, td, otelHTTPScope, testutil.IsClient)
		otelcClient := requireOneScopedSpan(t, td, otelcHTTPScope, testutil.IsClient)
		otelhttpBack := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /back-otelhttp"))
		plainBack := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /back-plain"))

		require.True(t, frontServer.ParentSpanID().IsEmpty(), "front server span must be the trace root")

		// Each client span is a child of the front server span.
		require.Equal(t, frontServer.SpanID(), otelhttpClient.ParentSpanID(),
			"otelhttp client span must be a child of the front server span")
		require.Equal(t, frontServer.SpanID(), otelcClient.ParentSpanID(),
			"otelc client span must be a child of the front server span")

		// Each backend server span follows the traceparent of its call, so the
		// downstream server span is a child of the client span that was in
		// charge of that call.
		require.Equal(t, otelhttpClient.SpanID(), otelhttpBack.ParentSpanID(),
			"backend span behind otelhttp must be a child of the otelhttp client span")
		require.Equal(t, otelcClient.SpanID(), plainBack.ParentSpanID(),
			"backend span behind the plain client must be a child of the otelc client span")

		testutil.RequireNoDanglingParents(t, td)
	})

	t.Run("open otelhttp response body does not suppress plain requests via GLS", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		frontPort := testutil.FreePort(t)
		backPort := testutil.FreePort(t)

		f.Start("httpclientcontrib",
			fmt.Sprintf("-front-port=%d", frontPort),
			fmt.Sprintf("-back-port=%d", backPort))
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", frontPort))
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", backPort))

		url := fmt.Sprintf("http://127.0.0.1:%d/call-open-body", frontPort)
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		require.NoError(t, err)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		require.Equal(t, http.StatusOK, resp.StatusCode)

		// Front server span, 1 otelhttp client span, 2 otelc client spans, and 3 backend server spans.
		f.WaitForSpans(7)

		td := f.Traces()
		f.RequireTraceCount(1)
		f.RequireSpansPerTrace(7)

		frontServer := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /call-open-body"))
		otelhttpClient := requireOneScopedSpan(t, td, otelHTTPScope, testutil.IsClient)
		otelhttpBack := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /back-otelhttp"))
		plainBgBack := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /back-plain-bg"))
		plainValBack := requireOneScopedSpan(t, td, "", testutil.IsServer, testutil.HasName("GET /back-plain-val"))

		otelcClients := findScopedSpans(td, otelcHTTPScope, testutil.IsClient)
		require.Len(t, otelcClients, 2, "plain requests with background/value contexts must not be suppressed by GLS")

		require.Equal(t, frontServer.SpanID(), otelhttpClient.ParentSpanID())
		require.Equal(t, otelhttpClient.SpanID(), otelhttpBack.ParentSpanID())
		for _, c := range otelcClients {
			require.Equal(t, otelhttpClient.SpanID(), c.ParentSpanID(),
				"plain client span created while otelhttp body is open should inherit GLS parent")
		}
		expectedParents := []pcommon.SpanID{otelcClients[0].SpanID(), otelcClients[1].SpanID()}
		require.Contains(t, expectedParents, plainBgBack.ParentSpanID())
		require.Contains(t, expectedParents, plainValBack.ParentSpanID())
		require.NotEqual(t, plainBgBack.ParentSpanID(), plainValBack.ParentSpanID())

		testutil.RequireNoDanglingParents(t, td)
	})
}

func findScopedSpans(td ptrace.Traces, scope string, matchers ...testutil.SpanMatcher) []ptrace.Span {
	var matches []ptrace.Span
	rs := td.ResourceSpans()
	for i := range rs.Len() {
		ss := rs.At(i).ScopeSpans()
		for j := range ss.Len() {
			scopeSpans := ss.At(j)
			if scope != "" && scopeSpans.Scope().Name() != scope {
				continue
			}
			spans := scopeSpans.Spans()
			for k := range spans.Len() {
				s := spans.At(k)
				match := true
				for _, m := range matchers {
					if !m(s) {
						match = false
						break
					}
				}
				if match {
					matches = append(matches, s)
				}
			}
		}
	}
	return matches
}

// requireOneScopedSpan returns the only span in the given instrumentation scope
// that matches all matchers. An empty scope matches every scope.
func requireOneScopedSpan(t *testing.T, td ptrace.Traces, scope string, matchers ...testutil.SpanMatcher) ptrace.Span {
	t.Helper()
	matches := findScopedSpans(td, scope, matchers...)
	require.Len(t, matches, 1, "expected exactly one span in scope %q matching the matchers", scope)
	return matches[0]
}
