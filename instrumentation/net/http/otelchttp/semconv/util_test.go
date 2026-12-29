// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/attribute"
)

func TestSplitHostPort(t *testing.T) {
	tests := []struct {
		name         string
		hostport     string
		expectedHost string
		expectedPort int
	}{
		{"host only", "example.com", "example.com", -1},
		{"host:port", "example.com:8080", "example.com", 8080},
		{"IPv4", "192.168.1.1", "192.168.1.1", -1},
		{"IPv4:port", "192.168.1.1:8080", "192.168.1.1", 8080},
		{"IPv6 brackets", "[::1]", "::1", -1},
		{"IPv6 brackets:port", "[::1]:8080", "::1", 8080},
		{"port only", ":8080", "", 8080},
		{"max valid port", "example.com:65535", "example.com", 65535},
		{"port zero", "example.com:0", "example.com", 0},
		{"empty port", "example.com:", "example.com", -1},
		{"signed port", "example.com:+80", "example.com", -1},
		{"port out of range", "example.com:70000", "example.com", -1},
		{"unclosed IPv6 bracket", "[bad", "", -1},
		{"empty", "", "", -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, port := SplitHostPort(tt.hostport)
			assert.Equal(t, tt.expectedHost, host)
			assert.Equal(t, tt.expectedPort, port)
		})
	}
}

func TestRequiredHTTPPort(t *testing.T) {
	tests := []struct {
		name     string
		https    bool
		port     int
		expected int
	}{
		{"HTTP default port", false, 80, -1},
		{"HTTP non-default", false, 8080, 8080},
		{"HTTPS default port", true, 443, -1},
		{"HTTPS non-default", true, 8443, 8443},
		{"zero port HTTP", false, 0, -1},
		{"zero port HTTPS", true, 0, -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := RequiredHTTPPort(tt.https, tt.port)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestNetProtocol(t *testing.T) {
	tests := []struct {
		proto           string
		expectedName    string
		expectedVersion string
	}{
		{"HTTP/1.1", "http", "1.1"},
		{"HTTP/2", "http", "2"},
		{"HTTP/3", "http", "3"},
		{"QUIC/1", "quic", "1"},
		{"SPDY/3", "spdy", "3"},
	}

	for _, tt := range tests {
		t.Run(tt.proto, func(t *testing.T) {
			name, version := NetProtocol(tt.proto)
			assert.Equal(t, tt.expectedName, name)
			assert.Equal(t, tt.expectedVersion, version)
		})
	}
}

func TestStandardizeHTTPMethod(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"GET", "GET"},
		{"get", "GET"},
		{"Post", "POST"},
		{"QUERY", HTTPMethodOther},
		{"query", HTTPMethodOther},
		{"CUSTOM", HTTPMethodOther},
		{"", HTTPMethodOther},
		{HTTPMethodOther, HTTPMethodOther},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := StandardizeHTTPMethod(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestParseKnownMethods(t *testing.T) {
	got := parseKnownMethods("GET, PROPFIND,POST")
	assert.Equal(t, "GET", got["GET"].Value.AsString())
	assert.Equal(t, "PROPFIND", got["PROPFIND"].Value.AsString())
	assert.Equal(t, "POST", got["POST"].Value.AsString())
	_, hasPut := got["PUT"]
	assert.False(t, hasPut, "override must fully replace defaults")

	empty := parseKnownMethods(" , , ")
	assert.Empty(t, empty)
}

func resetKnownMethodsForTest(t *testing.T) {
	t.Helper()
	knownMethodsOnce = sync.Once{}
	knownMethodsMap = nil
}

func TestKnownMethods(t *testing.T) {
	t.Cleanup(func() {
		t.Setenv(HTTPKnownMethodsEnv, "")
		resetKnownMethodsForTest(t)
	})

	t.Run("defaults", func(t *testing.T) {
		t.Setenv(HTTPKnownMethodsEnv, "")
		resetKnownMethodsForTest(t)

		got := knownMethods()
		assert.Equal(t, MethodLookup, got)
		_, hasQuery := got["QUERY"]
		assert.False(t, hasQuery, "QUERY is not a default known method")
	})

	t.Run("env override", func(t *testing.T) {
		t.Setenv(HTTPKnownMethodsEnv, "GET,QUERY,PROPFIND")
		resetKnownMethodsForTest(t)

		got := knownMethods()
		assert.Equal(t, "GET", got["GET"].Value.AsString())
		assert.Equal(t, "QUERY", got["QUERY"].Value.AsString())
		assert.Equal(t, "PROPFIND", got["PROPFIND"].Value.AsString())
		_, hasPost := got["POST"]
		assert.False(t, hasPost, "override must fully replace defaults")

		assert.Equal(t, "QUERY", StandardizeHTTPMethod("QUERY"))
		assert.Equal(t, "QUERY", SpanMethod("QUERY"))
	})
}

func TestRequestMethodAttrs(t *testing.T) {
	tests := []struct {
		name           string
		method         string
		wantMethod     string
		wantOriginal   string
		wantNoOriginal bool
	}{
		{name: "known", method: "GET", wantMethod: "GET", wantNoOriginal: true},
		{name: "case variant", method: "get", wantMethod: "GET", wantOriginal: "get"},
		{name: "unknown", method: "CUSTOM", wantMethod: HTTPMethodOther, wantOriginal: "CUSTOM"},
		{name: "QUERY not default", method: "QUERY", wantMethod: HTTPMethodOther, wantOriginal: "QUERY"},
		{name: "empty", method: "", wantMethod: HTTPMethodOther, wantNoOriginal: true},
		{name: "literal _OTHER", method: HTTPMethodOther, wantMethod: HTTPMethodOther, wantNoOriginal: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method, original := RequestMethodAttrs(tt.method)
			assert.Equal(t, "http.request.method", string(method.Key))
			assert.Equal(t, tt.wantMethod, method.Value.AsString())
			if tt.wantNoOriginal {
				assert.Equal(t, attribute.KeyValue{}, original)
				return
			}
			assert.Equal(t, "http.request.method_original", string(original.Key))
			assert.Equal(t, tt.wantOriginal, original.Value.AsString())
		})
	}
}

func TestSpanMethod(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"GET", "GET"},
		{"get", "GET"},
		{"QUERY", "HTTP"},
		{"CUSTOM", "HTTP"},
		{"", "HTTP"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.expected, SpanMethod(tt.input))
		})
	}
}

func TestHTTPClientSpanName(t *testing.T) {
	assert.Equal(t, "POST", HTTPClientSpanName("POST"))
	assert.Equal(t, "HTTP", HTTPClientSpanName("CUSTOM"))
	assert.Equal(t, "HTTP", HTTPClientSpanName(""))
}

func TestMethodLookup(t *testing.T) {
	tests := []struct {
		method string
		exists bool
	}{
		{"GET", true},
		{"POST", true},
		{"PUT", true},
		{"DELETE", true},
		{"PATCH", true},
		{"HEAD", true},
		{"OPTIONS", true},
		{"CONNECT", true},
		{"TRACE", true},
		{"QUERY", false},
		{"CUSTOM", false},
	}

	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			_, exists := MethodLookup[tt.method]
			assert.Equal(t, tt.exists, exists)
		})
	}
}

func TestHTTPRoute(t *testing.T) {
	tests := []struct {
		pattern  string
		expected string
	}{
		{"GET /api/users", "/api/users"},
		{"/api/users", "/api/users"},
		{"", ""},
		{"GET", ""},
	}

	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			result := HTTPRoute(tt.pattern)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestServerClientIP(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"192.168.1.1", "192.168.1.1"},
		{"192.168.1.1, 10.0.0.1", "192.168.1.1"},
		{"192.168.1.1, 10.0.0.1, 172.16.0.1", "192.168.1.1"},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := ServerClientIP(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestRedactQuery(t *testing.T) {
	tests := []struct {
		name     string
		rawQuery string
		want     string
	}{
		{"empty", "", ""},
		{"no sensitive keys unchanged", "color=blue&size=large", "color=blue&size=large"},
		{"sig redacted, key preserved", "color=blue&sig=abc123", "color=blue&sig=REDACTED"},
		{"aws signature redacted", "X-Amz-Signature=deadbeef", "X-Amz-Signature=REDACTED"},
		{"aws credential redacted", "X-Amz-Credential=AKIA/secret", "X-Amz-Credential=REDACTED"},
		{"aws security token redacted", "X-Amz-Security-Token=tok", "X-Amz-Security-Token=REDACTED"},
		{"google signature redacted", "X-Goog-Signature=sigval", "X-Goog-Signature=REDACTED"},
		// Restored to the spec's default list in semantic-conventions#3989:
		// AWSAccessKeyId is SigV2 query auth, Signature covers both SigV2 and
		// CloudFront signed URLs.
		{"aws access key id redacted", "AWSAccessKeyId=AKIAEXAMPLE", "AWSAccessKeyId=REDACTED"},
		{"bare signature redacted", "Signature=abc123", "Signature=REDACTED"},
		{
			"cloudfront signed url",
			"Expires=1&Signature=sig&Key-Pair-Id=K1",
			"Expires=1&Signature=REDACTED&Key-Pair-Id=K1",
		},
		{
			"order and non-sensitive preserved",
			"a=1&sig=secret&b=2&X-Amz-Signature=k&c=3",
			"a=1&sig=REDACTED&b=2&X-Amz-Signature=REDACTED&c=3",
		},
		{"matching is case-sensitive", "SIG=secret&Sig=secret2", "SIG=secret&Sig=secret2"},
		{"wrong-case aws key not redacted", "x-amz-signature=secret", "x-amz-signature=secret"},
		{"bare key without value unchanged", "sig&color=blue", "sig&color=blue"},
		{"empty sensitive value still redacted", "sig=", "sig=REDACTED"},
		{"repeated sensitive key both redacted", "sig=a&sig=b", "sig=REDACTED&sig=REDACTED"},
		// A server decodes the key before using it, so a percent encoded key names
		// the same parameter. Matching the raw spelling would let an encoded key
		// carry its secret through untouched.
		{"percent-encoded sig redacted", "s%69g=secret", "s%69g=REDACTED"},
		{"percent-encoded aws key redacted", "X-Amz-Sign%61ture=deadbeef", "X-Amz-Sign%61ture=REDACTED"},
		{"fully encoded sig redacted", "%73%69%67=secret", "%73%69%67=REDACTED"},
		{"encoding that changes case does not match", "S%49G=secret", "S%49G=secret"},
		{"undecodable key compared as written", "%zz=secret&sig=x", "%zz=secret&sig=REDACTED"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, RedactQuery(tt.rawQuery))
		})
	}
}

func TestRedactQueryNoSensitiveKeysAllocatesNothing(t *testing.T) {
	queries := []string{
		"",
		"color=blue&size=large",
		"q=opentelemetry&page=2&limit=25",
		"sig&color=blue",
		"SIG=secret",
		"x-amz-signature=secret",
	}

	for _, rawQuery := range queries {
		t.Run(rawQuery, func(t *testing.T) {
			allocs := testing.AllocsPerRun(100, func() {
				_ = RedactQuery(rawQuery)
			})
			assert.Zero(t, allocs, "query %q must not allocate", rawQuery)
			assert.Equal(t, rawQuery, RedactQuery(rawQuery))
		})
	}
}

func TestIsOTELExporterUserAgent(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
		want      bool
	}{
		{"trace exporter", "OTel OTLP Exporter Go/1.47.0", true},
		{"metrics exporter", "OTel Go OTLP over HTTP/protobuf metrics exporter/1.47.0", true},
		{"logs exporter", "OTel Go OTLP over HTTP/protobuf logs exporter/0.20.0", true},
		{"hyphenated prefix", "OTel-Go-OTLP/1.0", true},
		{"standard Go HTTP client", "Go-http-client/1.1", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsOTELExporterUserAgent(tt.userAgent))
		})
	}
}

func TestIsOTELExporterRequest(t *testing.T) {
	exporterReq := httptest.NewRequest(http.MethodPost, "http://localhost:4318/v1/traces", nil)
	exporterReq.Header.Set("User-Agent", "OTel OTLP Exporter Go/1.47.0")
	normalReq := httptest.NewRequest(http.MethodGet, "http://localhost:8080/hello", nil)
	normalReq.Header.Set("User-Agent", "Go-http-client/1.1")

	assert.False(t, IsOTELExporterRequest(nil))
	assert.False(t, IsOTELExporterRequest(normalReq))
	assert.True(t, IsOTELExporterRequest(exporterReq))
}
