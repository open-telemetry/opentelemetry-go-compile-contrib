// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHTTPTraceAttrs(t *testing.T) {
	tests := []struct {
		name string
		req  HTTPRequest
		want map[string]any
	}{
		{
			name: "every attribute",
			req: HTTPRequest{
				Method:        "purge",
				Path:          "/pets/7",
				Query:         "tag=a&sig=secret",
				Route:         "/pets/{id}",
				DefaultScheme: "https",
				ServerAddress: "api.example.com",
				ClientAddress: "203.0.113.7",
				Protocol:      "HTTP/1.1",
				Headers: http.Header{
					"User-Agent":       {"curl/8.7.1"},
					"X-Forwarded-Port": {"8443"},
				},
			},
			want: map[string]any{
				"http.request.method":          "_OTHER",
				"http.request.method_original": "purge",
				"url.path":                     "/pets/7",
				"url.query":                    "tag=a&sig=REDACTED",
				"http.route":                   "/pets/{id}",
				"url.scheme":                   "https",
				"server.address":               "api.example.com",
				"server.port":                  int64(8443),
				"client.address":               "203.0.113.7",
				"user_agent.original":          "curl/8.7.1",
				"network.protocol.version":     "1.1",
			},
		},
		{
			name: "empty request",
			want: map[string]any{"http.request.method": "_OTHER"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := HTTPTraceAttrs(tt.req)
			assert.Equal(t, tt.want, attrMap(got))
			// Every attribute is set once.
			assert.Len(t, got, len(tt.want))
			assert.LessOrEqual(t, len(got), httpAttrCount)
		})
	}
}

func TestHTTPTraceAttrsMethod(t *testing.T) {
	tests := []struct {
		method string
		want   map[string]any
	}{
		{method: "DELETE", want: map[string]any{"http.request.method": "DELETE"}},
		{
			method: "delete",
			want:   map[string]any{"http.request.method": "DELETE", "http.request.method_original": "delete"},
		},
		{
			method: "PURGE",
			want:   map[string]any{"http.request.method": "_OTHER", "http.request.method_original": "PURGE"},
		},
		{method: "_OTHER", want: map[string]any{"http.request.method": "_OTHER"}},
		{method: "", want: map[string]any{"http.request.method": "_OTHER"}},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			assert.Equal(t, tt.want, attrMap(HTTPTraceAttrs(HTTPRequest{Method: tt.method})))
		})
	}
}

func TestHTTPTraceAttrsQuery(t *testing.T) {
	tests := []struct {
		query string
		want  any
	}{
		{query: "", want: nil},
		{query: "a=1&b=2", want: "a=1&b=2"},
		{query: "a=1&sig=secret&flag", want: "a=1&sig=REDACTED&flag"},
		{query: "SIG=public", want: "SIG=public"},
		// An encoded key names the same parameter, as in the events of a
		// load balancer, which passes keys as they were sent.
		{query: "%73ig=secret&X%2DAmz%2DSignature=secret", want: "%73ig=REDACTED&X%2DAmz%2DSignature=REDACTED"},
		// A key that was escaped twice is not a sensitive one.
		{query: "%2573ig=public", want: "%2573ig=public"},
	}
	for _, tt := range tests {
		t.Run(tt.query, func(t *testing.T) {
			assert.Equal(t, tt.want, attrMap(HTTPTraceAttrs(HTTPRequest{Query: tt.query}))["url.query"])
		})
	}
}

func TestHTTPTraceAttrsScheme(t *testing.T) {
	tests := []struct {
		name          string
		forwarded     string
		defaultScheme string
		want          any
	}{
		{name: "forwarded protocol", forwarded: "http", defaultScheme: "https", want: "http"},
		{name: "forwarded protocol in upper case", forwarded: "HTTPS", want: "https"},
		{name: "default", defaultScheme: "https", want: "https"},
		{name: "unknown forwarded protocol is ignored", forwarded: "ws", defaultScheme: "https", want: "https"},
		{name: "unknown forwarded protocol without a default", forwarded: "ws", want: nil},
		{name: "neither", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := HTTPRequest{DefaultScheme: tt.defaultScheme, Headers: http.Header{}}
			if tt.forwarded != "" {
				req.Headers.Set("X-Forwarded-Proto", tt.forwarded)
			}
			assert.Equal(t, tt.want, attrMap(HTTPTraceAttrs(req))["url.scheme"])
		})
	}
}

func TestHTTPTraceAttrsServer(t *testing.T) {
	tests := []struct {
		name        string
		address     string
		host        string
		port        string
		wantAddress any
		wantPort    any
	}{
		{
			name:        "address of the event",
			address:     "api.example.com",
			host:        "other.example.com",
			wantAddress: "api.example.com",
		},
		{name: "Host header", host: "example.com", wantAddress: "example.com"},
		{name: "Host header with a port", host: "example.com:8080", wantAddress: "example.com"},
		{name: "IPv6 Host header with a port", host: "[2001:db8::1]:8080", wantAddress: "2001:db8::1"},
		{
			name:        "forwarded port",
			host:        "example.com:8080",
			port:        "8080",
			wantAddress: "example.com",
			wantPort:    int64(8080),
		},
		// A port without an address says nothing.
		{name: "port without an address", port: "443"},
		{name: "port that is not a number", host: "example.com", port: "https", wantAddress: "example.com"},
		{name: "port that is not positive", host: "example.com", port: "0", wantAddress: "example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := HTTPRequest{ServerAddress: tt.address, Headers: http.Header{}}
			if tt.host != "" {
				req.Headers.Set("Host", tt.host)
			}
			if tt.port != "" {
				req.Headers.Set("X-Forwarded-Port", tt.port)
			}
			attrs := attrMap(HTTPTraceAttrs(req))
			assert.Equal(t, tt.wantAddress, attrs["server.address"])
			assert.Equal(t, tt.wantPort, attrs["server.port"])
		})
	}
}

func TestHTTPTraceAttrsProtocol(t *testing.T) {
	tests := []struct {
		protocol string
		want     any
	}{
		{protocol: "HTTP/1.1", want: "1.1"},
		{protocol: "HTTP/2.0", want: "2.0"},
		{protocol: "HTTP/", want: nil},
		{protocol: "HTTP", want: nil},
		{protocol: "", want: nil},
		// The version of another protocol is not the HTTP version.
		{protocol: "WEBSOCKET/13", want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.protocol, func(t *testing.T) {
			attrs := attrMap(HTTPTraceAttrs(HTTPRequest{Protocol: tt.protocol}))
			assert.Equal(t, tt.want, attrs["network.protocol.version"])
		})
	}
}
