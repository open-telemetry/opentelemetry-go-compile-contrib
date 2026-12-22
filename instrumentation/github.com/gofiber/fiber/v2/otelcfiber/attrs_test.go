// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

// stubAddr is a net.Addr with a caller-controlled string form. It stands in for
// connection types whose addresses do not come from net.TCPAddr or net.UnixAddr.
type stubAddr struct {
	network string
	value   string
}

func (a stubAddr) Network() string {
	if a.network == "" {
		return "tcp"
	}
	return a.network
}

func (a stubAddr) String() string { return a.value }

func attrsAsMap(attrs []attribute.KeyValue) map[attribute.Key]attribute.Value {
	m := make(map[attribute.Key]attribute.Value, len(attrs))
	for _, kv := range attrs {
		m[kv.Key] = kv.Value
	}
	return m
}

func assertTraceAttrs(
	t *testing.T,
	got map[attribute.Key]attribute.Value,
	want map[attribute.Key]any,
	unexpected []attribute.Key,
) {
	t.Helper()

	for key, expected := range want {
		value, ok := got[key]
		require.True(t, ok, "expected attribute %q", key)
		assert.Equal(t, expected, value.AsInterface(), "attribute %q", key)
	}
	for _, key := range unexpected {
		_, ok := got[key]
		assert.False(t, ok, "unexpected attribute %q", key)
	}
}

func TestPeerAddressPort(t *testing.T) {
	tests := []struct {
		name        string
		addr        net.Addr
		wantAddress string
		wantPort    int
	}{
		{name: "nil address"},
		{name: "typed nil TCP address", addr: (*net.TCPAddr)(nil)},
		{
			name:        "IPv4",
			addr:        &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 8080},
			wantAddress: "192.0.2.10",
			wantPort:    8080,
		},
		{
			name:        "IPv6",
			addr:        &net.TCPAddr{IP: net.ParseIP("2001:db8::1"), Port: 8443},
			wantAddress: "2001:db8::1",
			wantPort:    8443,
		},
		{name: "IPv4 unspecified placeholder", addr: &net.TCPAddr{IP: net.IPv4zero}},
		{name: "IPv6 unspecified placeholder", addr: &net.TCPAddr{IP: net.IPv6zero}},
		{name: "TCP address without IP", addr: &net.TCPAddr{Port: 8080}},
		{
			name:        "IPv4 unspecified with port",
			addr:        &net.TCPAddr{IP: net.IPv4zero, Port: 8080},
			wantAddress: "0.0.0.0",
			wantPort:    8080,
		},
		{
			name:        "Unix socket",
			addr:        &net.UnixAddr{Name: "/tmp/otel.sock", Net: "unix"},
			wantAddress: "/tmp/otel.sock",
		},
		{name: "empty Unix socket", addr: &net.UnixAddr{Name: "", Net: "unix"}},
		{name: "typed nil Unix address", addr: (*net.UnixAddr)(nil)},
		{
			name:        "Unix socket path containing colon",
			addr:        &net.UnixAddr{Name: "/tmp/http:8080.sock", Net: "unix"},
			wantAddress: "/tmp/http:8080.sock",
		},
		{
			name:        "Unixgram socket path containing colon",
			addr:        &net.UnixAddr{Name: "/tmp/http:8080.sock", Net: "unixgram"},
			wantAddress: "/tmp/http:8080.sock",
		},
		{name: "custom IPv4 placeholder", addr: stubAddr{value: "0.0.0.0:0"}},
		{name: "custom IPv6 placeholder", addr: stubAddr{value: "[::]:0"}},
		{name: "custom IPv4 unspecified without port", addr: stubAddr{value: "0.0.0.0"}},
		{
			name:        "custom host and port",
			addr:        stubAddr{value: "198.51.100.7:9000"},
			wantAddress: "198.51.100.7",
			wantPort:    9000,
		},
		{
			name:        "custom IPv6 host and port",
			addr:        stubAddr{value: "[2001:db8::2]:9000"},
			wantAddress: "2001:db8::2",
			wantPort:    9000,
		},
		{
			name:        "custom zero port with host",
			addr:        stubAddr{value: "198.51.100.7:0"},
			wantAddress: "198.51.100.7",
		},
		{
			name:        "custom port out of range",
			addr:        stubAddr{value: "198.51.100.7:70000"},
			wantAddress: "198.51.100.7",
		},
		{
			name:        "custom non-numeric port",
			addr:        stubAddr{value: "198.51.100.7:http"},
			wantAddress: "198.51.100.7",
		},
		{
			name:        "custom signed port rejected",
			addr:        stubAddr{value: "198.51.100.7:+80"},
			wantAddress: "198.51.100.7",
		},
		{
			name:        "custom Unix socket path",
			addr:        stubAddr{value: "/var/run/otel.sock"},
			wantAddress: "/var/run/otel.sock",
		},
		{
			name:        "custom Unix network with colon-bearing path",
			addr:        stubAddr{network: "unix", value: "/tmp/http:8080.sock"},
			wantAddress: "/tmp/http:8080.sock",
		},
		{
			name:        "custom Unixgram network with colon-bearing path",
			addr:        stubAddr{network: "unixgram", value: "/var/run/otel:2.sock"},
			wantAddress: "/var/run/otel:2.sock",
		},
		{
			name:        "custom Unixpacket network with colon-bearing path",
			addr:        stubAddr{network: "unixpacket", value: "/var/run/otel:3.sock"},
			wantAddress: "/var/run/otel:3.sock",
		},
		{name: "custom empty address", addr: stubAddr{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			address, port := peerAddressPort(tt.addr)
			assert.Equal(t, tt.wantAddress, address)
			assert.Equal(t, tt.wantPort, port)
		})
	}
}

func TestBuildRequestTraceAttrs(t *testing.T) {
	tests := []struct {
		name       string
		info       requestAttrInfo
		want       map[attribute.Key]any
		unexpected []attribute.Key
	}{
		{
			name: "full request",
			info: requestAttrInfo{
				method:    "GET",
				path:      "/api/v1/users",
				rawQuery:  "q=1",
				scheme:    "https",
				host:      "example.com:8443",
				userAgent: "test-agent/1.0",
				clientIP:  "203.0.113.1",
			},
			want: map[attribute.Key]any{
				semconv.HTTPRequestMethodKey: "GET",
				semconv.URLPathKey:           "/api/v1/users",
				semconv.URLSchemeKey:         "https",
				semconv.URLQueryKey:          "q=1",
				semconv.ServerAddressKey:     "example.com",
				semconv.ServerPortKey:        int64(8443),
				semconv.UserAgentOriginalKey: "test-agent/1.0",
				semconv.ClientAddressKey:     "203.0.113.1",
			},
		},
		{
			name: "minimal request",
			info: requestAttrInfo{method: "GET", path: "/"},
			want: map[attribute.Key]any{
				semconv.HTTPRequestMethodKey: "GET",
				semconv.URLPathKey:           "/",
			},
			unexpected: []attribute.Key{
				semconv.HTTPRequestMethodOriginalKey,
				semconv.URLSchemeKey,
				semconv.URLQueryKey,
				semconv.ServerAddressKey,
				semconv.ServerPortKey,
				semconv.UserAgentOriginalKey,
				semconv.ClientAddressKey,
				semconv.NetworkProtocolNameKey,
				semconv.NetworkProtocolVersionKey,
				semconv.NetworkPeerAddressKey,
				semconv.NetworkPeerPortKey,
			},
		},
		{
			name: "host without port",
			info: requestAttrInfo{method: "GET", host: "example.com"},
			want: map[attribute.Key]any{
				semconv.ServerAddressKey: "example.com",
			},
			unexpected: []attribute.Key{semconv.ServerPortKey},
		},
		{
			name: "custom method records original method",
			info: requestAttrInfo{method: "PURGE"},
			want: map[attribute.Key]any{
				semconv.HTTPRequestMethodKey:         httpsemconv.HTTPMethodOther,
				semconv.HTTPRequestMethodOriginalKey: "PURGE",
			},
		},
		{
			name: "sensitive query parameters are redacted",
			info: requestAttrInfo{
				method:   "GET",
				path:     "/search",
				rawQuery: "ok=1&sig=secret&X-Goog-Signature=abc",
			},
			want: map[attribute.Key]any{
				semconv.URLQueryKey: "ok=1&sig=REDACTED&X-Goog-Signature=REDACTED",
			},
		},
		{
			name: "HTTP protocol omits protocol name",
			info: requestAttrInfo{method: "GET", proto: "HTTP/1.1"},
			want: map[attribute.Key]any{
				semconv.NetworkProtocolVersionKey: "1.1",
			},
			unexpected: []attribute.Key{semconv.NetworkProtocolNameKey},
		},
		{
			name: "non-HTTP protocol records name and version",
			info: requestAttrInfo{method: "GET", proto: "SPDY/3"},
			want: map[attribute.Key]any{
				semconv.NetworkProtocolNameKey:    "spdy",
				semconv.NetworkProtocolVersionKey: "3",
			},
		},
		{
			name: "real peer records address and port",
			info: requestAttrInfo{
				method:   "GET",
				peerAddr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 54321},
			},
			want: map[attribute.Key]any{
				semconv.NetworkPeerAddressKey: "127.0.0.1",
				semconv.NetworkPeerPortKey:    int64(54321),
			},
		},
		{
			name: "Unix socket peer records address without port",
			info: requestAttrInfo{
				method:   "GET",
				peerAddr: &net.UnixAddr{Name: "/tmp/otel.sock", Net: "unix"},
			},
			want: map[attribute.Key]any{
				semconv.NetworkPeerAddressKey: "/tmp/otel.sock",
			},
			unexpected: []attribute.Key{semconv.NetworkPeerPortKey},
		},
		{
			name: "placeholder peer omits peer attributes",
			info: requestAttrInfo{
				method:   "GET",
				peerAddr: &net.TCPAddr{IP: net.IPv4zero},
			},
			unexpected: []attribute.Key{
				semconv.NetworkPeerAddressKey,
				semconv.NetworkPeerPortKey,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := attrsAsMap(buildRequestTraceAttrs(tt.info))
			assertTraceAttrs(t, got, tt.want, tt.unexpected)
		})
	}
}

func TestResponseTraceAttrs(t *testing.T) {
	boom := errors.New("boom")

	tests := []struct {
		name       string
		info       responseAttrInfo
		want       map[attribute.Key]any
		unexpected []attribute.Key
	}{
		{
			name: "successful response",
			info: responseAttrInfo{statusCode: 200, statusKnown: true, route: "/users/:id"},
			want: map[attribute.Key]any{
				semconv.HTTPRouteKey:              "/users/:id",
				semconv.HTTPResponseStatusCodeKey: int64(200),
			},
			unexpected: []attribute.Key{semconv.ErrorTypeKey},
		},
		{
			name: "records positive body sizes",
			info: responseAttrInfo{
				statusCode:   200,
				statusKnown:  true,
				reqBodySize:  12,
				respBodySize: 34,
			},
			want: map[attribute.Key]any{
				semconv.HTTPResponseStatusCodeKey: int64(200),
				semconv.HTTPRequestBodySizeKey:    int64(12),
				semconv.HTTPResponseBodySizeKey:   int64(34),
			},
		},
		{
			name: "omits zero body sizes",
			info: responseAttrInfo{statusCode: 204, statusKnown: true},
			want: map[attribute.Key]any{
				semconv.HTTPResponseStatusCodeKey: int64(204),
			},
			unexpected: []attribute.Key{
				semconv.HTTPRequestBodySizeKey,
				semconv.HTTPResponseBodySizeKey,
			},
		},
		{
			name: "4xx omits error.type",
			info: responseAttrInfo{statusCode: 404, statusKnown: true, route: "/users/:id", err: boom},
			want: map[attribute.Key]any{
				semconv.HTTPRouteKey:              "/users/:id",
				semconv.HTTPResponseStatusCodeKey: int64(404),
			},
			unexpected: []attribute.Key{semconv.ErrorTypeKey},
		},
		{
			name: "explicit 503 sets error.type",
			info: responseAttrInfo{statusCode: 503, statusKnown: true, route: "/busy"},
			want: map[attribute.Key]any{
				semconv.HTTPRouteKey:              "/busy",
				semconv.HTTPResponseStatusCodeKey: int64(503),
				semconv.ErrorTypeKey:              "503",
			},
		},
		{
			name: "unknown status with error falls back to error type",
			info: responseAttrInfo{err: boom},
			want: map[attribute.Key]any{
				semconv.ErrorTypeKey: "*errors.errorString",
			},
			unexpected: []attribute.Key{
				semconv.HTTPResponseStatusCodeKey,
				semconv.HTTPRouteKey,
			},
		},
		{
			name:       "unknown status without error has no attributes",
			info:       responseAttrInfo{},
			unexpected: []attribute.Key{semconv.ErrorTypeKey, semconv.HTTPResponseStatusCodeKey},
		},
		{
			name: "known success ignores error",
			info: responseAttrInfo{statusCode: 200, statusKnown: true, err: boom},
			want: map[attribute.Key]any{
				semconv.HTTPResponseStatusCodeKey: int64(200),
			},
			unexpected: []attribute.Key{semconv.ErrorTypeKey},
		},
		{
			name: "known zero status is omitted",
			info: responseAttrInfo{statusKnown: true},
			unexpected: []attribute.Key{
				semconv.HTTPResponseStatusCodeKey,
				semconv.ErrorTypeKey,
			},
		},
		{
			name: "unknown status never records the code even when nonzero",
			info: responseAttrInfo{statusCode: 500},
			unexpected: []attribute.Key{
				semconv.HTTPResponseStatusCodeKey,
				semconv.ErrorTypeKey,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := attrsAsMap(responseTraceAttrs(tt.info))
			assertTraceAttrs(t, got, tt.want, tt.unexpected)
		})
	}
}
