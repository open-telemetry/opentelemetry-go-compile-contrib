// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v9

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

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Every command and pipeline the hooks trace records
// db.client.operation.duration, so that its latency can be watched whatever
// the trace sampler keeps. The measurement is taken whether or not the span
// is sampled, and covers the same time as the span.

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

// metricAttrs returns the attributes of a measurement: the span's without
// db.query.text and network.transport, to keep the cardinality bounded.
func metricAttrs(spanAttrs []attribute.KeyValue) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, len(spanAttrs))
	for _, kv := range spanAttrs {
		if kv.Key == otelsemconv.DBQueryTextKey || kv.Key == otelsemconv.NetworkTransportKey ||
			kv.Key == otelsemconv.DBOperationBatchSizeKey {
			continue
		}
		attrs = append(attrs, kv)
	}
	return attrs
}

// recordDuration records the time since start with attrs, and with
// error.type when err is not nil, set as on the span.
func recordDuration(ctx context.Context, start time.Time, attrs []attribute.KeyValue, err error) {
	h := operationDuration()
	if h == nil {
		return
	}
	elapsed := time.Since(start).Seconds()
	if err != nil {
		attrs = append(slices.Clip(attrs), otelsemconv.ErrorType(err))
	}
	h.Record(ctx, elapsed, metric.WithAttributeSet(attribute.NewSet(attrs...)))
}
