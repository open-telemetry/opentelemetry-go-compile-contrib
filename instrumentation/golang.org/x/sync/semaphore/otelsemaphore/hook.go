// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package semaphore provides compile-time OpenTelemetry instrumentation for
// golang.org/x/sync/semaphore.
package semaphore

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otelc/pkg/hook"
	"golang.org/x/sync/semaphore"

	"go.opentelemetry.io/otelc-contrib/pkg/otelcconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/semaphore/otelsemaphore"
	instrumentationKey  = "semaphore"

	metricAcquireWait = "semaphore.acquire.wait"

	enabledKey = "semaphore.enabled"
	startKey   = "semaphore.acquire.start"
	ctxKey     = "semaphore.acquire.ctx"

	outcomeSuccess = "success"
	outcomeFailure = "failure"
)

type semaphoreEnabler struct{}

func (semaphoreEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var (
	logger = runtime.Logger()
	//nolint:gochecknoglobals // process-wide instrumentation gate
	enabler = semaphoreEnabler{}

	//nolint:gochecknoglobals // created once, on the first measurement
	initOnce    sync.Once
	acquireWait metric.Float64Histogram
)

// acquireWaitBucketBoundaries returns the bucket boundaries, in seconds, for
// semaphore.acquire.wait.
func acquireWaitBucketBoundaries() []float64 {
	return []float64{0.0001, 0.0005, 0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

// initMetrics creates the acquire-wait histogram on first use from the global
// meter provider, which forwards to the provider the application sets later.
func initMetrics() {
	initOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		h, err := meter.Float64Histogram(
			metricAcquireWait,
			metric.WithDescription("Time spent waiting to acquire semaphore capacity."),
			metric.WithUnit("s"),
			metric.WithExplicitBucketBoundaries(acquireWaitBucketBoundaries()...),
		)
		if err != nil {
			logger.Error("failed to create semaphore.acquire.wait.duration histogram", "error", err)
		}
		acquireWait = h
	})
}

// BeforeAcquire matches:
//
//	func (s *Weighted) Acquire(ctx context.Context, n int64) error
func BeforeAcquire(
	ictx hook.HookContext,
	s *semaphore.Weighted,
	ctx context.Context,
	n int64,
) {
	if !runtime.Ready() || !enabler.Enable() {
		return
	}

	if s == nil || ctx == nil || n < 0 {
		return
	}

	initMetrics()
	ictx.SetKeyData(enabledKey, true)
	ictx.SetKeyData(startKey, time.Now())
	ictx.SetKeyData(ctxKey, ctx)
}

// AfterAcquire matches the return value:
//
//	error
func AfterAcquire(
	ictx hook.HookContext,
	err error,
) {
	enabled, ok := ictx.GetKeyData(enabledKey).(bool)
	if !ok || !enabled {
		return
	}

	start, ok := ictx.GetKeyData(startKey).(time.Time)
	if !ok {
		return
	}

	h := acquireWait
	if h == nil {
		return
	}

	ctx, _ := ictx.GetKeyData(ctxKey).(context.Context)
	if ctx == nil {
		ctx = context.Background()
	}

	outcome := outcomeSuccess
	if err != nil {
		outcome = outcomeFailure
	}

	h.Record(
		ctx,
		time.Since(start).Seconds(),
		metric.WithAttributes(
			otelcconv.SemaphoreAcquireOutcome(outcome),
		),
	)
}
