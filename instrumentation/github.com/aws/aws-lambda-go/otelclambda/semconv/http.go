// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

const (
	schemeHTTP   = "http"
	schemeHTTPS  = "https"
	protocolHTTP = "http"

	// httpAttrCount is the most attributes HTTPTraceAttrs returns.
	httpAttrCount = 11
)

// HTTPRequest is the request of an HTTP event, normalized over the event
// sources.
type HTTPRequest struct {
	Method string
	Path   string
	// Query is the raw query string, as it was sent.
	Query string
	// Route is the route that matched the request, empty when the event
	// source has none.
	Route string
	// DefaultScheme is used when X-Forwarded-Proto is missing or not http(s).
	DefaultScheme string
	// ServerAddress is the host of the request. The Host header is used when
	// it is empty.
	ServerAddress string
	ClientAddress string
	// Protocol is the protocol with its version, such as HTTP/1.1.
	Protocol string
	Headers  http.Header
}

// HTTPTraceAttrs returns the HTTP server attributes of req. The values of
// sensitive query parameters are redacted.
func HTTPTraceAttrs(req HTTPRequest) []attribute.KeyValue {
	return appendHTTPAttrs(make([]attribute.KeyValue, 0, httpAttrCount), req)
}

func appendHTTPAttrs(attrs []attribute.KeyValue, req HTTPRequest) []attribute.KeyValue {
	// The known methods follow OTEL_INSTRUMENTATION_HTTP_KNOWN_METHODS. The
	// original is kept only when it is not what http.request.method says.
	method := httpsemconv.StandardizeHTTPMethod(req.Method)
	attrs = append(attrs, semconv.HTTPRequestMethodKey.String(method))
	if req.Method != "" && req.Method != method {
		attrs = append(attrs, semconv.HTTPRequestMethodOriginal(req.Method))
	}
	if req.Path != "" {
		attrs = append(attrs, semconv.URLPath(req.Path))
	}
	if req.Query != "" {
		attrs = append(attrs, semconv.URLQuery(httpsemconv.RedactQuery(req.Query)))
	}
	if req.Route != "" {
		attrs = append(attrs, semconv.HTTPRoute(req.Route))
	}

	scheme := strings.ToLower(req.Headers.Get("X-Forwarded-Proto"))
	if scheme != schemeHTTP && scheme != schemeHTTPS {
		scheme = req.DefaultScheme
	}
	if scheme != "" {
		attrs = append(attrs, semconv.URLScheme(scheme))
	}

	address := req.ServerAddress
	if address == "" {
		address, _ = httpsemconv.SplitHostPort(req.Headers.Get("Host"))
	}
	if address != "" {
		attrs = append(attrs, semconv.ServerAddress(address))
		if port, err := strconv.Atoi(req.Headers.Get("X-Forwarded-Port")); err == nil && port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	if req.ClientAddress != "" {
		attrs = append(attrs, semconv.ClientAddress(req.ClientAddress))
	}
	if userAgent := req.Headers.Get("User-Agent"); userAgent != "" {
		attrs = append(attrs, semconv.UserAgentOriginal(userAgent))
	}
	if name, version := httpsemconv.NetProtocol(req.Protocol); name == protocolHTTP && version != "" {
		attrs = append(attrs, semconv.NetworkProtocolVersion(version))
	}
	return attrs
}
