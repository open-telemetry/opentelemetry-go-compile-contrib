// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pgx

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Every Query, Batch, CopyFrom and Prepare the tracer handles records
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

// call is what a Trace*Start hook hands to the matching Trace*End hook
// through the context: the span of the call and the measurement of its
// duration.
type call struct {
	span  trace.Span
	start time.Time
	// attrs are the attributes of the measurement, the span's without
	// db.query.text, db.collection.name and network.transport, to keep the
	// cardinality bounded.
	attrs []attribute.KeyValue
	// err is the first error a query of a batch returned, see
	// TraceBatchQuery. It is used when the batch itself ends without one.
	err error
}

func newCall(span trace.Span, conn *pgx.Conn, op string) *call {
	attrs := make([]attribute.KeyValue, 0, expectedConnAttrs+1)
	for _, kv := range connAttributes(conn) {
		if kv.Key != semconv.NetworkTransportKey {
			attrs = append(attrs, kv)
		}
	}
	if op != "" {
		attrs = append(attrs, semconv.DBOperationName(op))
	}
	return &call{span: span, start: time.Now(), attrs: attrs}
}

// record records the time since c started, with error.type and
// db.response.status_code when err is not nil, set as on the span.
func (c *call) record(ctx context.Context, err error) {
	h := operationDuration()
	if h == nil {
		return
	}
	elapsed := time.Since(c.start).Seconds()
	attrs := c.attrs
	if err != nil {
		attrs = append(slices.Clip(attrs), errorAttributes(err)...)
	}
	h.Record(ctx, elapsed, metric.WithAttributeSet(attribute.NewSet(attrs...)))
}
