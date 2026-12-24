// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v7

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Every request PerformRequest makes records db.client.operation.duration,
// so that its latency can be watched whatever the trace sampler keeps. The
// measurement is taken whether or not the span is sampled, and covers the
// same time as the span.

//nolint:gochecknoglobals // created once, on the first measurement
var (
	durationOnce sync.Once
	duration     metric.Float64Histogram
)

// operationDurationBuckets returns the bucket boundaries, in seconds, that the
// database semantic conventions recommend for db.client.operation.duration.
func operationDurationBuckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

// operationDuration returns the db.client.operation.duration histogram, or
// nil if it could not be created. It is created on first use from the global
// meter provider, which forwards to the provider the application sets later.
func operationDuration() metric.Float64Histogram {
	durationOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter(instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()))
		h, err := dbconv.NewClientOperationDuration(meter,
			metric.WithExplicitBucketBoundaries(operationDurationBuckets()...))
		if err != nil {
			// The spans are still recorded.
			otel.Handle(err)
			return
		}
		duration = h.Inst()
	})
	return duration
}

// metricAttrs returns the attributes every measurement of operation carries.
// The span's index, batch size, HTTP method, URL path and transport are left
// out: the index can be a new name every day and the path can hold document
// IDs, so they would make the number of series unbounded.
func metricAttrs(operation string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{semconv.DBSystemNameElasticsearch}
	if operation != "" {
		attrs = append(attrs, semconv.DBOperationName(operation))
	}
	return attrs
}

// recordDuration records the time since start with attrs and the outcome
// attributes, error.type and db.response.status_code, set as on the span.
func recordDuration(ctx context.Context, start time.Time, attrs []attribute.KeyValue, outcome ...attribute.KeyValue) {
	h := operationDuration()
	if h == nil {
		return
	}
	elapsed := time.Since(start).Seconds()
	all := make([]attribute.KeyValue, 0, len(attrs)+len(outcome))
	all = append(all, attrs...)
	all = append(all, outcome...)
	h.Record(ctx, elapsed, metric.WithAttributeSet(attribute.NewSet(all...)))
}
