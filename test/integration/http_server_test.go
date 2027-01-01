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
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestHTTPServer(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "httpserver", "go", "build", "-a")

	testCases := []struct {
		name   string
		scheme string
		path   string
		method string
		status int
	}{
		{
			name:   "basic",
			scheme: "http",
			path:   "/hello",
			method: "GET",
			status: http.StatusOK,
		},
		{
			name:   "informational response",
			scheme: "http",
			path:   "/informational",
			method: "GET",
			status: http.StatusCreated,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f := testutil.NewTestFixture(t)
			port := testutil.FreePort(t)

			f.Start("httpserver", fmt.Sprintf("-port=%d", port))
			testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

			url := fmt.Sprintf("%s://127.0.0.1:%d%s?name=test", tc.scheme, port, tc.path)
			resp, err := http.Get(url)
			require.NoError(t, err)
			defer resp.Body.Close()
			require.Equal(t, tc.status, resp.StatusCode)
			f.WaitForSpans(1)

			span := f.RequireSingleSpan()
			testutil.RequireHTTPServerSemconv(
				t,
				span,
				tc.method,
				tc.path,
				tc.scheme,
				int64(tc.status),
				int64(port),
				"127.0.0.1",
				"Go-http-client/1.1",
				"1.1",
				"127.0.0.1",
			)

			testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), tc.path)
			require.Equal(t, tc.method+" "+tc.path, span.Name())
		})
	}

	t.Run("OTel exporter request skipped", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		port := testutil.FreePort(t)

		f.Start("httpserver", fmt.Sprintf("-port=%d", port))
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

		exporterReq, err := http.NewRequestWithContext(
			t.Context(),
			http.MethodPost,
			fmt.Sprintf("http://127.0.0.1:%d/hello?name=exporter", port),
			nil,
		)
		require.NoError(t, err)
		exporterReq.Header.Set("User-Agent", "OTel OTLP Exporter Go/1.47.0")

		exporterResp, err := http.DefaultClient.Do(exporterReq)
		require.NoError(t, err)
		require.NoError(t, exporterResp.Body.Close())
		require.Equal(t, http.StatusOK, exporterResp.StatusCode)

		normalURL := fmt.Sprintf("http://127.0.0.1:%d/hello?name=client", port)
		normalReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, normalURL, nil)
		require.NoError(t, err)

		normalResp, err := http.DefaultClient.Do(normalReq)
		require.NoError(t, err)
		require.NoError(t, normalResp.Body.Close())
		require.Equal(t, http.StatusOK, normalResp.StatusCode)

		f.WaitForSpans(1)
		span := f.RequireSingleSpan()
		testutil.RequireAttribute(t, span, string(semconv.URLQueryKey), "name=client")
	})

	t.Run("nested ServeMux with WithContext and StripPrefix", func(t *testing.T) {
		nestedCases := []struct {
			name      string
			path      string
			wantRoute string
		}{
			{
				name:      "middleware WithContext",
				path:      "/mw/orders/9",
				wantRoute: "/mw/orders/{id}",
			},
			{
				name:      "StripPrefix",
				path:      "/v2/items/3",
				wantRoute: "/items/{id}",
			},
		}

		for _, tc := range nestedCases {
			t.Run(tc.name, func(t *testing.T) {
				f := testutil.NewTestFixture(t)
				port := testutil.FreePort(t)

				f.Start("httpserver", fmt.Sprintf("-port=%d", port))
				testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

				resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, tc.path))
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				require.Equal(t, http.StatusOK, resp.StatusCode)

				f.WaitForSpans(1)
				span := f.RequireSingleSpan()
				testutil.RequireAttribute(t, span, string(semconv.HTTPRouteKey), tc.wantRoute)
				require.Equal(t, "GET "+tc.wantRoute, span.Name())
			})
		}
	})

	t.Run("baggage scope cleanup after normal and panic returns", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			panicQuery string
			wantError  bool
		}{
			{name: "normal"},
			{name: "panic", panicQuery: "?panic=true", wantError: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := testutil.NewTestFixture(t)
				port := testutil.FreePort(t)
				f.Start("httpserver", fmt.Sprintf("-port=%d", port))
				testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))

				req, err := http.NewRequest(
					http.MethodGet,
					fmt.Sprintf("http://127.0.0.1:%d/baggage/scope%s", port, tc.panicQuery),
					nil,
				)
				require.NoError(t, err)
				req.Header.Set("Baggage", "tenant=request")
				resp, requestErr := http.DefaultClient.Do(req)
				if tc.wantError {
					require.Error(t, requestErr)
					if resp != nil {
						require.NoError(t, resp.Body.Close())
					}
				} else {
					require.NoError(t, requestErr)
					body, readErr := io.ReadAll(resp.Body)
					require.NoError(t, readErr)
					require.NoError(t, resp.Body.Close())
					require.Equal(t, "true", string(body), "child must inherit request baggage")
				}

				releaseResp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/baggage/release", port))
				require.NoError(t, err)
				body, readErr := io.ReadAll(releaseResp.Body)
				require.NoError(t, readErr)
				require.NoError(t, releaseResp.Body.Close())
				require.Equal(t, http.StatusOK, releaseResp.StatusCode)
				require.Equal(
					t,
					"inherited-and-empty",
					string(body),
					"child must inherit baggage during the request and see it cleared after request completion",
				)
			})
		}
	})
}
