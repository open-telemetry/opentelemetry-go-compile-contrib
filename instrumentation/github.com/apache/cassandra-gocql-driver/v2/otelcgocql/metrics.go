// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package gocql

import (
	"context"
	"slices"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"

	gocqlsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Every query, batch, and connect call the observers record also records
// db.client.operation.duration, regardless of whether its trace span is sampled.

//nolint:gochecknoglobals // created once, on the first measurement
var (
	durationOnce sync.Once
	duration     dbconv.ClientOperationDuration
)

// operationDuration returns the db.client.operation.duration histogram. It is
// created on first use from the global meter provider, which forwards to the
// provider the application sets later.
func operationDuration() dbconv.ClientOperationDuration {
	durationOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter(instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()))
		// On error, NewClientOperationDuration returns a noop wrapper so spans still record.
		h, err := dbconv.NewClientOperationDuration(meter,
			metric.WithExplicitBucketBoundaries(gocqlsemconv.OperationDurationBuckets()...))
		if err != nil {
			otel.Handle(err)
		}
		duration = h
	})
	return duration
}

// recordDuration records end-start in seconds using attrs plus error.type when err != nil.
func recordDuration(ctx context.Context, start, end time.Time, attrs []attribute.KeyValue, err error) {
	elapsed := end.Sub(start).Seconds()
	if elapsed < 0 {
		elapsed = 0
	}
	if err != nil {
		attrs = append(slices.Clip(attrs), otelsemconv.ErrorType(err))
	}
	operationDuration().RecordSet(ctx, elapsed, attribute.NewSet(attrs...))
}
