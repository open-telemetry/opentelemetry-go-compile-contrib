// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"

	chsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/ClickHouse/clickhouse-go/v2/otelcclickhouse/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// Every native call the instrumentation traces records
// db.client.operation.duration, so that its latency can be watched whatever
// the trace sampler keeps. The measurement is taken for every call the
// instrumentation handles, sampled or not, and covers the same time as the
// span of the call.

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
		// On error the histogram is a no-op: the spans are still recorded.
		h, err := dbconv.NewClientOperationDuration(meter,
			metric.WithExplicitBucketBoundaries(chsemconv.OperationDurationBuckets()...))
		if err != nil {
			otel.Handle(err)
		}
		duration = h
	})
	return duration
}

// timedCall is a call whose duration is recorded when it returns.
type timedCall struct {
	start time.Time
	// req has no Query: the metric does not carry db.query.text.
	req chsemconv.Request
}

func newTimedCall(op string, server chsemconv.Server) timedCall {
	return timedCall{start: time.Now(), req: chsemconv.Request{Operation: op, Server: server}}
}

// record records the time since c started, with error.type and
// db.response.status_code when err is not nil.
func (c timedCall) record(ctx context.Context, err error) {
	elapsed := time.Since(c.start).Seconds()
	attrs := chsemconv.ClientMetricAttrs(c.req)
	if err != nil {
		attrs = append(attrs, chsemconv.ErrorAttrs(exceptionCode(err))...)
	}
	operationDuration().Record(ctx, elapsed, dbconv.SystemNameClickHouse, attrs...)
}
