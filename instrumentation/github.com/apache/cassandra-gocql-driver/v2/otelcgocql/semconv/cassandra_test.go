// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
)

func TestQueryClientTraceAttrs(t *testing.T) {
	tests := []struct {
		name     string
		req      QueryRequest
		expected map[string]interface{}
	}{
		{
			name: "basic select with keyspace and host",
			req: QueryRequest{
				OpName:    "SELECT",
				Statement: "SELECT * FROM users",
				Keyspace:  "my_keyspace",
				Host:      net.ParseIP("127.0.0.1"),
				Port:      9042,
			},
			expected: map[string]interface{}{
				"db.system.name":    "cassandra",
				"db.operation.name": "SELECT",
				"db.query.text":     "SELECT * FROM users",
				"db.namespace":      "my_keyspace",
				"server.address":    "127.0.0.1",
				"server.port":       int64(9042),
			},
		},
		{
			name: "no keyspace and no host",
			req: QueryRequest{
				OpName:    "",
				Statement: "",
			},
			expected: map[string]interface{}{
				"db.system.name": "cassandra",
				"db.query.text":  "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := QueryClientTraceAttrs(tt.req)

			attrMap := make(map[string]interface{})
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

func TestBatchClientTraceAttrs(t *testing.T) {
	req := BatchRequest{
		Statement: "INSERT INTO a VALUES (1); UPDATE b SET x = 2",
		BatchSize: 2,
		Keyspace:  "batch_ks",
		Host:      net.ParseIP("10.0.0.1"),
		Port:      9042,
	}

	attrs := BatchClientTraceAttrs(req)

	attrMap := make(map[string]interface{})
	for _, attr := range attrs {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}

	assert.Equal(t, "cassandra", attrMap["db.system.name"])
	assert.Equal(t, "BATCH", attrMap["db.operation.name"])
	assert.Equal(t, int64(2), attrMap["db.operation.batch.size"])
	assert.Equal(t, "batch_ks", attrMap["db.namespace"])
	assert.Equal(t, "10.0.0.1", attrMap["server.address"])
	assert.Equal(t, int64(9042), attrMap["server.port"])
}

func TestConnectClientTraceAttrs(t *testing.T) {
	req := ConnectRequest{
		Host: net.ParseIP("10.0.0.2"),
		Port: 9042,
	}

	attrs := ConnectClientTraceAttrs(req)

	attrMap := make(map[string]interface{})
	for _, attr := range attrs {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}

	assert.Equal(t, "cassandra", attrMap["db.system.name"])
	assert.Equal(t, "CONNECT", attrMap["db.operation.name"])
	assert.Equal(t, "10.0.0.2", attrMap["server.address"])
	assert.Equal(t, int64(9042), attrMap["server.port"])
}

func TestConnectClientTraceAttrs_NoHost(t *testing.T) {
	attrs := ConnectClientTraceAttrs(ConnectRequest{})

	attrMap := make(map[string]interface{})
	for _, attr := range attrs {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}

	require.Len(t, attrMap, 2)
	assert.Equal(t, "cassandra", attrMap["db.system.name"])
	assert.Equal(t, "CONNECT", attrMap["db.operation.name"])
}

func TestQueryClientMetricAttrs(t *testing.T) {
	req := QueryRequest{
		OpName:    "SELECT",
		Statement: "SELECT * FROM users WHERE id = 1",
		Keyspace:  "app_ks",
		Host:      net.ParseIP("10.0.0.1"),
		Port:      9042,
	}

	attrMap := toAttrMap(QueryClientMetricAttrs(req))
	assert.Equal(t, map[string]any{
		"db.system.name":    "cassandra",
		"db.operation.name": "SELECT",
		"db.namespace":      "app_ks",
		"server.address":    "10.0.0.1",
		"server.port":       int64(9042),
	}, attrMap)
	assert.NotContains(t, attrMap, "db.query.text")
}

func TestBatchClientMetricAttrs(t *testing.T) {
	req := BatchRequest{
		Statement: "INSERT INTO a VALUES (1); UPDATE b SET x = 2",
		BatchSize: 2,
		Keyspace:  "batch_ks",
		Host:      net.ParseIP("10.0.0.1"),
		Port:      9042,
	}

	attrMap := toAttrMap(BatchClientMetricAttrs(req))
	assert.Equal(t, map[string]any{
		"db.system.name":    "cassandra",
		"db.operation.name": "BATCH",
		"db.namespace":      "batch_ks",
		"server.address":    "10.0.0.1",
		"server.port":       int64(9042),
	}, attrMap)
	assert.NotContains(t, attrMap, "db.query.text")
	assert.NotContains(t, attrMap, "db.operation.batch.size")
}

func TestConnectClientMetricAttrs(t *testing.T) {
	attrMap := toAttrMap(ConnectClientMetricAttrs(ConnectRequest{
		Host: net.ParseIP("10.0.0.2"),
		Port: 9042,
	}))
	assert.Equal(t, map[string]any{
		"db.system.name":    "cassandra",
		"db.operation.name": "CONNECT",
		"server.address":    "10.0.0.2",
		"server.port":       int64(9042),
	}, attrMap)
}

func TestOperationDurationBuckets(t *testing.T) {
	assert.Equal(t, []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}, OperationDurationBuckets())
}

func toAttrMap(attrs []attribute.KeyValue) map[string]any {
	attrMap := make(map[string]any, len(attrs))
	for _, attr := range attrs {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}
	return attrMap
}

func TestServerPortRange(t *testing.T) {
	host := net.ParseIP("10.0.0.2")
	tests := []struct {
		name string
		port int
		want int64 // 0 means server.port is not set
	}{
		{"lowest port", 1, 1},
		{"default native port", 9042, 9042},
		{"highest port", 65535, 65535},
		{"port above 65535", 65536, 0},
		{"port far out of range", 99999, 0},
		{"port zero", 0, 0},
		{"negative port", -1, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builders := map[string][]attribute.KeyValue{
				"query trace":    QueryClientTraceAttrs(QueryRequest{Host: host, Port: tt.port}),
				"query metric":   QueryClientMetricAttrs(QueryRequest{Host: host, Port: tt.port}),
				"batch trace":    BatchClientTraceAttrs(BatchRequest{Host: host, Port: tt.port}),
				"batch metric":   BatchClientMetricAttrs(BatchRequest{Host: host, Port: tt.port}),
				"connect trace":  ConnectClientTraceAttrs(ConnectRequest{Host: host, Port: tt.port}),
				"connect metric": ConnectClientMetricAttrs(ConnectRequest{Host: host, Port: tt.port}),
			}
			for kind, attrs := range builders {
				got := toAttrMap(attrs)
				assert.Equal(t, "10.0.0.2", got["server.address"], kind)
				if tt.want == 0 {
					assert.NotContains(t, got, "server.port", kind)
				} else {
					assert.Equal(t, tt.want, got["server.port"], kind)
				}
			}
		})
	}
}
