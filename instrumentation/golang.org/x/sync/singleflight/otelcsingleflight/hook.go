// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package singleflight provides compile-time OpenTelemetry instrumentation for
// golang.org/x/sync/singleflight.
package singleflight

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otelc/pkg/hook"
	"golang.org/x/sync/singleflight"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/singleflight/otelcsingleflight"
	instrumentationKey  = "singleflight"

	metricTotalCalls      = "singleflight.total.calls"
	metricTotalExecutions = "singleflight.total.executions"

	unitCalls      = "{call}"
	unitExecutions = "{execution}"

	enabledKey = "singleflight.do.enabled"

	fnParamIndex = 2
)

type doCallState struct {
	executed bool
}

type singleflightEnabler struct{}

func (singleflightEnabler) Enable() bool { return runtime.Instrumented(instrumentationKey) }

//nolint:gochecknoglobals // process-wide instrumentation gate
var enabler = singleflightEnabler{}

//nolint:gochecknoglobals // created once, on the first measurement
var (
	initOnce        sync.Once
	totalCalls      metric.Int64Counter
	totalExecutions metric.Int64Counter
)

func initMetrics() {
	initOnce.Do(func() {
		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		calls, err := meter.Int64Counter(
			metricTotalCalls,
			metric.WithDescription("Number of calls to singleflight.Group.Do."),
			metric.WithUnit(unitCalls),
		)
		if err != nil {
			runtime.Logger().Error("failed to create "+metricTotalCalls, "error", err)
		} else {
			totalCalls = calls
		}
		executions, err := meter.Int64Counter(
			metricTotalExecutions,
			metric.WithDescription("Number of executions of the function passed to singleflight.Group.Do."),
			metric.WithUnit(unitExecutions),
		)
		if err != nil {
			runtime.Logger().Error("failed to create "+metricTotalExecutions, "error", err)
		} else {
			totalExecutions = executions
		}
	})
}

//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeDo(ictx hook.HookContext, g *singleflight.Group, _ string, fn func() (any, error)) {
	if !runtime.Ready() || !enabler.Enable() {
		return
	}

	if g == nil || fn == nil {
		return
	}

	initMetrics()
	state := &doCallState{}
	ictx.SetKeyData(enabledKey, state)

	wrapped := func() (any, error) {
		state.executed = true
		return fn()
	}

	ictx.SetParam(fnParamIndex, wrapped)
}

func AfterDo(ictx hook.HookContext, _ any, err error, _ bool) {
	state, ok := ictx.GetKeyData(enabledKey).(*doCallState)
	if !ok {
		return
	}

	var opts []metric.AddOption
	if err != nil {
		opts = append(opts, metric.WithAttributes(semconv.ErrorType(err)))
	}

	ctx := context.Background()
	if totalCalls != nil {
		totalCalls.Add(ctx, 1, opts...)
	}
	if state.executed && totalExecutions != nil {
		totalExecutions.Add(ctx, 1, opts...)
	}
}
