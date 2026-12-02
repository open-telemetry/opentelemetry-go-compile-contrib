// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

type RedisRequest struct {
	Endpoint  string
	FullName  string
	Statement string
}

// redisClientRequestAttrCap is the most attributes RedisClientRequestTraceAttrs
// can return: five required fields plus server.port.
const redisClientRequestAttrCap = 6

const failoverClientPlaceholder = "FailoverClient"

// RedisClientRequestTraceAttrs returns trace attributes for a Redis client request.
func RedisClientRequestTraceAttrs(req RedisRequest) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, redisClientRequestAttrCap)
	attrs = append(attrs,
		semconv.DBSystemNameRedis,
		semconv.DBOperationName(req.FullName),
	)
	transport := semconv.NetworkTransportTCP
	if isUnixSocketPath(req.Endpoint) {
		// A client built with Network "unix" carries the socket path as its
		// address. It has no port, and splitting it at a colon would cut the
		// path short.
		attrs = append(attrs, semconv.ServerAddress(req.Endpoint))
		transport = semconv.NetworkTransportUnix
	} else {
		attrs = append(attrs, tcpServerAttrs(req.Endpoint)...)
	}
	attrs = append(attrs, transport, semconv.DBQueryText(req.Statement))
	return attrs
}

// tcpServerAttrs returns the server address and port of a TCP endpoint.
func tcpServerAttrs(endpoint string) []attribute.KeyValue {
	host, portStr, err := net.SplitHostPort(endpoint)
	if err != nil {
		host = endpoint
	}
	host = strings.TrimPrefix(host, "[")
	host = strings.TrimSuffix(host, "]")
	if host == "" || host == failoverClientPlaceholder {
		return nil
	}
	attrs := []attribute.KeyValue{semconv.ServerAddress(host)}
	if err == nil {
		if port, convErr := strconv.Atoi(portStr); convErr == nil && port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	return attrs
}

// isUnixSocketPath reports whether endpoint is the address of a Unix domain
// socket. go-redis keeps the socket path in Options.Addr, and a TCP address
// never starts with a slash.
func isUnixSocketPath(endpoint string) bool {
	return strings.HasPrefix(endpoint, "/")
}
