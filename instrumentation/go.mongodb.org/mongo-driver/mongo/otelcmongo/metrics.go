// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"net"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/event"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/go.mongodb.org/mongo-driver/mongo/otelcmongo"
	defaultMongoPort    = 27017
)

// operationDurationBuckets returns the bucket boundaries, in seconds, that the
// database semantic conventions recommend for db.client.operation.duration.
func operationDurationBuckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

// durationRecorder records db.client.operation.duration for each finished
// command. The upstream otelmongo package for the v1 driver records spans only,
// so the metric is recorded here, with the attributes the v2 package uses.
type durationRecorder struct {
	duration dbconv.ClientOperationDuration
}

func newDurationRecorder() *durationRecorder {
	meter := otel.GetMeterProvider().Meter(
		instrumentationName,
		metric.WithInstrumentationVersion(runtime.ModuleVersion()),
	)
	duration, err := dbconv.NewClientOperationDuration(meter,
		metric.WithExplicitBucketBoundaries(operationDurationBuckets()...))
	if err != nil {
		// The instrument is a no-op then, and the spans are still recorded.
		otel.Handle(err)
	}
	return &durationRecorder{duration: duration}
}

// succeeded records a successful command. db.response.status_code is left out:
// the server reports success as {ok: 1}, which is not a status code.
//
// ctx is the context of the operation. otelmongo keeps the command span to
// itself, so an exemplar links to the span that was active for the operation.
func (r *durationRecorder) succeeded(ctx context.Context, e *event.CommandSucceededEvent) {
	host, port := peerInfo(e.ConnectionID)
	r.duration.RecordSet(ctx, e.Duration.Seconds(), attribute.NewSet(
		semconv.DBSystemNameMongoDB,
		semconv.DBOperationName(e.CommandName),
		semconv.DBNamespace(e.DatabaseName),
		semconv.NetworkPeerAddress(host),
		semconv.NetworkPeerPort(port),
		semconv.NetworkTransportTCP,
	))
}

// failed records a failed command. The v1 driver reports the failure only as
// text, so error.type is the server's code name when the text starts with one,
// as in "(NamespaceNotFound) ns not found", and _OTHER otherwise. The rest of
// the text is never used, since it can hold values from the command.
func (r *durationRecorder) failed(ctx context.Context, e *event.CommandFailedEvent) {
	host, port := peerInfo(e.ConnectionID)
	r.duration.RecordSet(ctx, e.Duration.Seconds(), attribute.NewSet(
		semconv.DBSystemNameMongoDB,
		semconv.DBOperationName(e.CommandName),
		semconv.NetworkPeerAddress(host),
		semconv.NetworkPeerPort(port),
		semconv.NetworkTransportTCP,
		errorType(e.Failure),
	))
}

// errorType returns error.type for the failure text of a command.
func errorType(failure string) attribute.KeyValue {
	if rest, ok := strings.CutPrefix(failure, "("); ok {
		if name, _, closed := strings.Cut(rest, ")"); closed && isCodeName(name) {
			return semconv.ErrorTypeKey.String(name)
		}
	}
	return semconv.ErrorTypeOther
}

// isCodeName reports whether s looks like a MongoDB error code name, such as
// NamespaceNotFound or DuplicateKey.
func isCodeName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// peerInfo returns the host and port from a driver connection ID such as
// "localhost:27017[-3]", defaulting to MongoDB's port when it has none.
func peerInfo(connectionID string) (string, int) {
	addr, _, _ := strings.Cut(connectionID, "[-")
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return addr, defaultMongoPort
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return host, defaultMongoPort
	}
	return host, port
}
