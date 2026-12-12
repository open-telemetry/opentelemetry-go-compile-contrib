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
	Endpoint string
	// Network is the client's Options.Network, such as "tcp" or "unix". When
	// it is empty, an Endpoint that starts with a slash is treated as a Unix
	// socket path, which is what go-redis infers for such an address.
	Network   string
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
	if isUnixSocket(req) {
		// A client built with Network "unix" carries the socket path as its
		// address. It has no port, and splitting it at a colon would cut the
		// path short.
		if req.Endpoint != "" {
			attrs = append(attrs, semconv.ServerAddress(req.Endpoint))
		}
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
		// net.SplitHostPort does not check the range of the port.
		if port, convErr := strconv.ParseUint(portStr, 10, 16); convErr == nil && port > 0 {
			attrs = append(attrs, semconv.ServerPort(int(port)))
		}
	}
	return attrs
}

// isUnixSocket reports whether req targets a Unix domain socket. An explicit
// Network wins, so a relative path such as "redis.sock" or an abstract socket
// such as "@redis" is still recognized. Without one, go-redis picks "unix" for
// an address that starts with a slash, and a TCP address never does.
func isUnixSocket(req RedisRequest) bool {
	if req.Network != "" {
		return req.Network == "unix"
	}
	return strings.HasPrefix(req.Endpoint, "/")
}
