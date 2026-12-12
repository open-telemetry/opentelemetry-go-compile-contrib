// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRedisClientRequestTraceAttrs(t *testing.T) {
	tests := []struct {
		name     string
		req      RedisRequest
		expected map[string]any
	}{
		{
			name: "basic GET command",
			req: RedisRequest{
				Endpoint:  "localhost:6379",
				FullName:  "get",
				Statement: "get mykey",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "get",
				"server.address":    "localhost",
				"server.port":       int64(6379),
				"network.transport": "tcp",
				"db.query.text":     "get mykey",
			},
		},
		{
			name: "SET command with value",
			req: RedisRequest{
				Endpoint:  "redis.example.com:6380",
				FullName:  "set",
				Statement: "set mykey myvalue",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "set",
				"server.address":    "redis.example.com",
				"server.port":       int64(6380),
				"network.transport": "tcp",
				"db.query.text":     "set mykey myvalue",
			},
		},
		{
			name: "HSET command",
			req: RedisRequest{
				Endpoint:  "127.0.0.1:6379",
				FullName:  "hset",
				Statement: "hset myhash field1 value1",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "hset",
				"server.address":    "127.0.0.1",
				"server.port":       int64(6379),
				"network.transport": "tcp",
				"db.query.text":     "hset myhash field1 value1",
			},
		},
		{
			name: "pipeline command",
			req: RedisRequest{
				Endpoint:  "localhost:6379",
				FullName:  "pipeline",
				Statement: "pipeline get/set/del/...",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "pipeline",
				"server.address":    "localhost",
				"server.port":       int64(6379),
				"network.transport": "tcp",
				"db.query.text":     "pipeline get/set/del/...",
			},
		},
		{
			name: "empty fields",
			req: RedisRequest{
				Endpoint:  "",
				FullName:  "",
				Statement: "",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "",
				"network.transport": "tcp",
				"db.query.text":     "",
			},
		},
		{
			name: "placeholder endpoint",
			req: RedisRequest{
				Endpoint:  "FailoverClient",
				FullName:  "get",
				Statement: "get key",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "get",
				"network.transport": "tcp",
				"db.query.text":     "get key",
			},
		},
		{
			name: "ipv6 with port",
			req: RedisRequest{
				Endpoint:  "[::1]:6379",
				FullName:  "get",
				Statement: "get key",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "get",
				"server.address":    "::1",
				"server.port":       int64(6379),
				"network.transport": "tcp",
				"db.query.text":     "get key",
			},
		},
		{
			name: "ipv6 without port",
			req: RedisRequest{
				Endpoint:  "::1",
				FullName:  "get",
				Statement: "get key",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "get",
				"server.address":    "::1",
				"network.transport": "tcp",
				"db.query.text":     "get key",
			},
		},
		{
			name: "bracketed ipv6 without port",
			req: RedisRequest{
				Endpoint:  "[::1]",
				FullName:  "get",
				Statement: "get key",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "get",
				"server.address":    "::1",
				"network.transport": "tcp",
				"db.query.text":     "get key",
			},
		},
		{
			name: "endpoint without port",
			req: RedisRequest{
				Endpoint:  "redis.local",
				FullName:  "ping",
				Statement: "ping",
			},
			expected: map[string]any{
				"db.system.name":    "redis",
				"db.operation.name": "ping",
				"server.address":    "redis.local",
				"network.transport": "tcp",
				"db.query.text":     "ping",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := RedisClientRequestTraceAttrs(tt.req)

			attrMap := make(map[string]any)
			for _, attr := range attrs {
				attrMap[string(attr.Key)] = attr.Value.AsInterface()
			}

			require.Len(t, attrMap, len(tt.expected), "attribute count mismatch")

			for key, expectedVal := range tt.expected {
				actualVal, ok := attrMap[key]
				require.True(t, ok, "expected attribute %s not found", key)
				assert.Equal(t, expectedVal, actualVal, "attribute %s value mismatch", key)
			}
		})
	}
}

func TestRedisClientRequestTraceAttrs_ContainsDBSystemRedis(t *testing.T) {
	req := RedisRequest{
		Endpoint:  "localhost:6379",
		FullName:  "get",
		Statement: "get key",
	}

	attrs := RedisClientRequestTraceAttrs(req)

	found := false
	for _, attr := range attrs {
		if string(attr.Key) == "db.system.name" && attr.Value.AsString() == "redis" {
			found = true
			break
		}
	}
	assert.True(t, found, "should contain db.system.name=redis attribute")
}

func TestRedisClientRequestTraceAttrs_DoesNotGrowWhenPortPresent(t *testing.T) {
	attrs := RedisClientRequestTraceAttrs(RedisRequest{
		Endpoint:  "localhost:6379",
		FullName:  "get",
		Statement: "get key",
	})

	require.Len(t, attrs, 6)
	assert.Equal(t, redisClientRequestAttrCap, cap(attrs),
		"a 5-element literal that then appends server.port grows the slice")
}

func TestRedisClientRequestTraceAttrs_ContainsNetworkTransportTCP(t *testing.T) {
	req := RedisRequest{
		Endpoint:  "localhost:6379",
		FullName:  "get",
		Statement: "get key",
	}

	attrs := RedisClientRequestTraceAttrs(req)

	found := false
	for _, attr := range attrs {
		if string(attr.Key) == "network.transport" && attr.Value.AsString() == "tcp" {
			found = true
			break
		}
	}
	assert.True(t, found, "should contain network.transport=tcp attribute")
}

func TestRedisClientRequestTraceAttrs_UnixSocket(t *testing.T) {
	for _, socket := range []string{"/var/run/redis/redis.sock", "/var/run/redis:6379/redis.sock"} {
		t.Run(socket, func(t *testing.T) {
			attrs := RedisClientRequestTraceAttrs(RedisRequest{
				Endpoint:  socket,
				FullName:  "get",
				Statement: "get key",
			})

			attrMap := make(map[string]any, len(attrs))
			for _, attr := range attrs {
				attrMap[string(attr.Key)] = attr.Value.AsInterface()
			}

			assert.Equal(t, socket, attrMap["server.address"])
			assert.NotContains(t, attrMap, "server.port")
			assert.Equal(t, "unix", attrMap["network.transport"])
		})
	}
}

func TestRedisClientRequestTraceAttrs_Network(t *testing.T) {
	tests := []struct {
		name          string
		req           RedisRequest
		wantAddress   string
		wantPort      int64
		wantTransport string
	}{
		{"relative socket path", RedisRequest{Endpoint: "redis.sock", Network: "unix"}, "redis.sock", 0, "unix"},
		{
			"dot relative socket path",
			RedisRequest{Endpoint: "./redis.sock", Network: "unix"},
			"./redis.sock",
			0,
			"unix",
		},
		{"abstract socket", RedisRequest{Endpoint: "@redis", Network: "unix"}, "@redis", 0, "unix"},
		{
			"socket path with colon",
			RedisRequest{Endpoint: "run/redis:1/redis.sock", Network: "unix"},
			"run/redis:1/redis.sock",
			0,
			"unix",
		},
		{"absolute path without network", RedisRequest{Endpoint: "/tmp/redis.sock"}, "/tmp/redis.sock", 0, "unix"},
		{"tcp network", RedisRequest{Endpoint: "localhost:6379", Network: "tcp"}, "localhost", 6379, "tcp"},
		{"tcp4 network", RedisRequest{Endpoint: "127.0.0.1:6379", Network: "tcp4"}, "127.0.0.1", 6379, "tcp"},
		{"tcp without network", RedisRequest{Endpoint: "localhost:6379"}, "localhost", 6379, "tcp"},
		{"highest port", RedisRequest{Endpoint: "localhost:65535"}, "localhost", 65535, "tcp"},
		{"port above 65535", RedisRequest{Endpoint: "localhost:65536"}, "localhost", 0, "tcp"},
		{"port far out of range", RedisRequest{Endpoint: "localhost:99999"}, "localhost", 0, "tcp"},
		{"port zero", RedisRequest{Endpoint: "localhost:0"}, "localhost", 0, "tcp"},
		{"non-numeric port", RedisRequest{Endpoint: "localhost:redis"}, "localhost", 0, "tcp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.req.FullName = "get"
			tt.req.Statement = "get key"
			attrMap := make(map[string]any)
			for _, attr := range RedisClientRequestTraceAttrs(tt.req) {
				attrMap[string(attr.Key)] = attr.Value.AsInterface()
			}
			assert.Equal(t, tt.wantAddress, attrMap["server.address"])
			if tt.wantPort == 0 {
				assert.NotContains(t, attrMap, "server.port")
			} else {
				assert.Equal(t, tt.wantPort, attrMap["server.port"])
			}
			assert.Equal(t, tt.wantTransport, attrMap["network.transport"])
		})
	}
}

func TestRedisClientRequestTraceAttrs_UnixWithoutAddress(t *testing.T) {
	attrMap := make(map[string]any)
	for _, attr := range RedisClientRequestTraceAttrs(RedisRequest{Network: "unix", FullName: "get"}) {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}
	assert.NotContains(t, attrMap, "server.address")
	assert.Equal(t, "unix", attrMap["network.transport"])
}
