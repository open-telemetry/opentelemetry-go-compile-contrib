// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package semconv builds attributes and metric boundaries for Cassandra CQL
// client telemetry following OpenTelemetry database semantic conventions.
package semconv

import (
	"math"
	"net"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// QueryRequest describes a single CQL query observation for building trace attributes.
type QueryRequest struct {
	OpName    string
	Statement string
	Keyspace  string
	Host      net.IP
	Port      int
}

// appendEndpointAttrs appends optional keyspace, server.address, and server.port
// attributes. A port outside 1-65535 is left out: gocql parses the port of a
// host string, and takes ClusterConfig.Port, without checking the range.
func appendEndpointAttrs(attrs []attribute.KeyValue, keyspace string, host net.IP, port int) []attribute.KeyValue {
	if keyspace != "" {
		attrs = append(attrs, semconv.DBNamespace(keyspace))
	}
	if len(host) > 0 {
		attrs = append(attrs, semconv.ServerAddress(host.String()))
	}
	if port > 0 && port <= math.MaxUint16 {
		attrs = append(attrs, semconv.ServerPort(port))
	}
	return attrs
}

// QueryClientTraceAttrs returns trace attributes for a single CQL query.
func QueryClientTraceAttrs(req QueryRequest) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		semconv.DBSystemNameCassandra,
		semconv.DBQueryText(req.Statement),
	}
	if req.OpName != "" {
		attrs = append(attrs, semconv.DBOperationName(req.OpName))
	}
	return appendEndpointAttrs(attrs, req.Keyspace, req.Host, req.Port)
}

// QueryClientMetricAttrs returns bounded-cardinality metric attributes for a single CQL query.
func QueryClientMetricAttrs(req QueryRequest) []attribute.KeyValue {
	const metricAttrCap = 6
	attrs := make([]attribute.KeyValue, 0, metricAttrCap)
	attrs = append(attrs, semconv.DBSystemNameCassandra)
	if req.OpName != "" {
		attrs = append(attrs, semconv.DBOperationName(req.OpName))
	}
	return appendEndpointAttrs(attrs, req.Keyspace, req.Host, req.Port)
}

// BatchRequest describes a batch of CQL statements for building trace attributes.
type BatchRequest struct {
	Statement string
	BatchSize int
	Keyspace  string
	Host      net.IP
	Port      int
}

// BatchClientTraceAttrs returns trace attributes for a CQL batch.
func BatchClientTraceAttrs(req BatchRequest) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		semconv.DBSystemNameCassandra,
		semconv.DBOperationName("BATCH"),
		semconv.DBQueryText(req.Statement),
		semconv.DBOperationBatchSize(req.BatchSize),
	}
	return appendEndpointAttrs(attrs, req.Keyspace, req.Host, req.Port)
}

// BatchClientMetricAttrs returns bounded-cardinality metric attributes for a CQL batch.
func BatchClientMetricAttrs(req BatchRequest) []attribute.KeyValue {
	const metricAttrCap = 6
	attrs := make([]attribute.KeyValue, 0, metricAttrCap)
	attrs = append(attrs,
		semconv.DBSystemNameCassandra,
		semconv.DBOperationName("BATCH"),
	)
	return appendEndpointAttrs(attrs, req.Keyspace, req.Host, req.Port)
}

// ConnectRequest describes a connection attempt for building trace attributes.
type ConnectRequest struct {
	Host net.IP
	Port int
}

// ConnectClientTraceAttrs returns trace attributes for a connection attempt.
func ConnectClientTraceAttrs(req ConnectRequest) []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		semconv.DBSystemNameCassandra,
		semconv.DBOperationName("CONNECT"),
	}
	return appendEndpointAttrs(attrs, "", req.Host, req.Port)
}

// ConnectClientMetricAttrs returns metric attributes for a connection attempt.
func ConnectClientMetricAttrs(req ConnectRequest) []attribute.KeyValue {
	return ConnectClientTraceAttrs(req)
}

// OperationDurationBuckets returns the bucket boundaries, in seconds, that the
// database semantic conventions recommend for db.client.operation.duration.
func OperationDurationBuckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}
