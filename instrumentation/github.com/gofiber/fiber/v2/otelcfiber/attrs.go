// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net"
	"strconv"
	"strings"

	"github.com/gofiber/fiber/v2"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

const (
	protocolHTTP = "http"

	// maxRequestTraceAttrs is the largest number of attributes
	// buildRequestTraceAttrs can emit: method attributes plus every
	// conditional request attribute.
	maxRequestTraceAttrs = 13
)

type requestAttrInfo struct {
	method    string
	path      string
	rawQuery  string
	scheme    string
	host      string
	userAgent string
	clientIP  string
	proto     string
	peerAddr  net.Addr
}

type responseAttrInfo struct {
	statusCode   int
	statusKnown  bool
	route        string
	reqBodySize  int64
	respBodySize int64
	err          error
}

// requestTraceAttrs collects the HTTP server span attributes known before
// routing. Every string sourced from *fiber.Ctx is cloned because Ctx strings
// alias fasthttp's pooled buffers under Fiber's default Immutable: false
// setting.
func requestTraceAttrs(c *fiber.Ctx, method, ua string) []attribute.KeyValue {
	return buildRequestTraceAttrs(requestAttrInfo{
		method:    method,
		path:      strings.Clone(c.Path()),
		rawQuery:  string(c.Request().URI().QueryString()),
		scheme:    cloneScheme(c.Protocol()),
		host:      strings.Clone(c.Hostname()),
		userAgent: strings.Clone(ua),
		clientIP:  strings.Clone(c.IP()),
		proto:     string(c.Request().Header.Protocol()),
		peerAddr:  c.Context().RemoteAddr(),
	})
}

func buildRequestTraceAttrs(info requestAttrInfo) []attribute.KeyValue {
	methodAttr, methodOriginal := httpsemconv.RequestMethodAttrs(info.method)
	host, port := httpsemconv.SplitHostPort(info.host)
	protoName, protoVersion := httpsemconv.NetProtocol(info.proto)
	peerAddress, peerPort := peerAddressPort(info.peerAddr)

	attrs := make([]attribute.KeyValue, 0, maxRequestTraceAttrs)
	attrs = append(attrs, methodAttr)
	if methodOriginal != (attribute.KeyValue{}) {
		attrs = append(attrs, methodOriginal)
	}
	if info.path != "" {
		attrs = append(attrs, semconv.URLPath(info.path))
	}
	if info.scheme != "" {
		attrs = append(attrs, semconv.URLScheme(info.scheme))
	}
	if info.rawQuery != "" {
		attrs = append(attrs, semconv.URLQuery(httpsemconv.RedactQuery(info.rawQuery)))
	}
	if host != "" {
		attrs = append(attrs, semconv.ServerAddress(host))
		if port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	if peerAddress != "" {
		attrs = append(attrs, semconv.NetworkPeerAddress(peerAddress))
		if peerPort > 0 {
			attrs = append(attrs, semconv.NetworkPeerPort(peerPort))
		}
	}
	if protoName != "" && protoName != protocolHTTP {
		attrs = append(attrs, semconv.NetworkProtocolName(protoName))
	}
	if protoVersion != "" {
		attrs = append(attrs, semconv.NetworkProtocolVersion(protoVersion))
	}
	if info.userAgent != "" {
		attrs = append(attrs, semconv.UserAgentOriginal(info.userAgent))
	}
	if info.clientIP != "" {
		attrs = append(attrs, semconv.ClientAddress(info.clientIP))
	}
	return attrs
}

// responseTraceAttrs returns the HTTP server span attributes known once
// routing and request handling have finished. A 4xx response is a client
// error, so it never carries error.type.
func responseTraceAttrs(info responseAttrInfo) []attribute.KeyValue {
	errAttr := errorTypeAttr(info)
	statusRecorded := info.statusKnown && info.statusCode > 0

	count := 0
	if info.route != "" {
		count++
	}
	if statusRecorded {
		count++
	}
	if info.reqBodySize > 0 {
		count++
	}
	if info.respBodySize > 0 {
		count++
	}
	if errAttr != (attribute.KeyValue{}) {
		count++
	}

	attrs := make([]attribute.KeyValue, 0, count)
	if info.route != "" {
		attrs = append(attrs, semconv.HTTPRoute(info.route))
	}
	if statusRecorded {
		attrs = append(attrs, semconv.HTTPResponseStatusCode(info.statusCode))
	}
	if info.reqBodySize > 0 {
		attrs = append(attrs, semconv.HTTPRequestBodySizeKey.Int64(info.reqBodySize))
	}
	if info.respBodySize > 0 {
		attrs = append(attrs, semconv.HTTPResponseBodySizeKey.Int64(info.respBodySize))
	}
	if errAttr != (attribute.KeyValue{}) {
		attrs = append(attrs, errAttr)
	}
	return attrs
}

// errorTypeAttr returns the error.type attribute for a failed response, or the
// zero KeyValue when the response is not a server failure. A known status uses
// the status code; an unknown status falls back to the Go type of the error.
func errorTypeAttr(info responseAttrInfo) attribute.KeyValue {
	if !info.statusKnown {
		if info.err != nil {
			return semconv.ErrorType(info.err)
		}
		return attribute.KeyValue{}
	}
	if info.statusCode >= fiber.StatusInternalServerError {
		return semconv.ErrorTypeKey.String(strconv.Itoa(info.statusCode))
	}
	return attribute.KeyValue{}
}

// peerAddressPort extracts the peer address and port from a connection's
// remote address. Placeholder addresses that carry no peer information, such
// as fasthttp's zero TCP address "0.0.0.0:0" used by in-process tests, are
// reported as an empty address and port 0. Unix socket addresses are kept as
// their full path with no port, even when the path contains a colon that
// cannot be separated from a port.
func peerAddressPort(addr net.Addr) (string, int) {
	if addr == nil {
		return "", 0
	}
	switch v := addr.(type) {
	case *net.TCPAddr:
		if v == nil {
			return "", 0
		}
	case *net.UnixAddr:
		if v == nil {
			return "", 0
		}
		return v.Name, 0
	}
	hostport := addr.String()
	if hostport == "" {
		return "", 0
	}
	if strings.HasPrefix(addr.Network(), "unix") {
		return hostport, 0
	}
	host, port := httpsemconv.SplitHostPort(hostport)
	if host == "" {
		return "", 0
	}
	if port <= 0 {
		if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
			return "", 0
		}
		return host, 0
	}
	return host, port
}
