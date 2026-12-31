// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package singleflight provides compile-time OpenTelemetry instrumentation for
// golang.org/x/sync/singleflight.
package singleflight

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
	"golang.org/x/sync/singleflight"
)

// setupMetrics points the singleflight counters at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	initOnce = sync.Once{}
	totalCalls = nil
	totalExecutions = nil
	t.Cleanup(func() {
		initOnce = sync.Once{}
		totalCalls = nil
		totalExecutions = nil
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func enableSingleflight(t *testing.T) {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", instrumentationKey)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_SDK_DISABLED", "false")
}

func counterPoints(
	t *testing.T,
	reader *sdkmetric.ManualReader,
	metricName string,
	wantUnit string,
) []metricdata.DataPoint[int64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != instrumentationName {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != metricName {
				continue
			}
			assert.Equal(t, wantUnit, m.Unit)
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "%s must be an int64 counter", metricName)
			return sum.DataPoints
		}
	}
	return nil
}

func pointAttrs(p metricdata.DataPoint[int64]) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range p.Attributes.ToSlice() {
		m[kv.Key] = kv.Value
	}
	return m
}

func countByErrorType(points []metricdata.DataPoint[int64]) map[string]int64 {
	counts := map[string]int64{}
	for _, p := range points {
		key := "none"
		if v, ok := pointAttrs(p)[semconv.ErrorTypeKey]; ok {
			key = v.AsString()
		}
		counts[key] += p.Value
	}
	return counts
}

// runDoHooks simulates the hooks around one Do call. execute reports whether
// this call's wrapped fn was invoked (the leader path).
func runDoHooks(t *testing.T, execute bool, fnErr error) {
	t.Helper()
	ictx := hooktest.NewMockHookContext()
	fnCalled := false
	BeforeDo(ictx, &singleflight.Group{}, "key", func() (any, error) {
		fnCalled = true
		return "value", fnErr
	})
	wrapped, ok := ictx.GetParam(2).(func() (any, error))
	require.True(t, ok, "BeforeDo must replace fn with a wrapper")
	if execute {
		_, err := wrapped()
		if fnErr == nil {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
	}
	assert.Equal(t, execute, fnCalled)
	AfterDo(ictx, "value", fnErr, !execute)
}

func TestSingleflightEnabler(t *testing.T) {
	tests := []struct {
		name        string
		enabled     string
		disabled    string
		sdkDisabled string
		want        bool
	}{
		{
			name:    "enabled explicitly",
			enabled: instrumentationKey,
			want:    true,
		},
		{
			name:     "disabled explicitly",
			disabled: instrumentationKey,
			want:     false,
		},
		{
			name:    "not in enabled list",
			enabled: "nethttp",
			want:    false,
		},
		{
			name: "default enabled when no env set",
			want: true,
		},
		{
			name:    "enabled with multiple instrumentations",
			enabled: "nethttp," + instrumentationKey + ",grpc",
			want:    true,
		},
		{
			name:     "disabled with multiple instrumentations",
			disabled: instrumentationKey + ",grpc",
			want:     false,
		},
		{
			name:        "sdk disabled",
			sdkDisabled: "true",
			want:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", tt.enabled)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", tt.disabled)
			t.Setenv("OTEL_SDK_DISABLED", tt.sdkDisabled)
			assert.Equal(t, tt.want, enabler.Enable())
		})
	}
}

func TestInstrumentationConstants(t *testing.T) {
	assert.Equal(t,
		"go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/singleflight/otelcsingleflight",
		instrumentationName,
	)
	assert.Equal(t, "singleflight", instrumentationKey)
	assert.Equal(t, "singleflight.total.calls", metricTotalCalls)
	assert.Equal(t, "singleflight.total.executions", metricTotalExecutions)
}

func TestBeforeDoSkipsInvalidCalls(t *testing.T) {
	tests := []struct {
		name  string
		group *singleflight.Group
		fn    func() (any, error)
	}{
		{
			name:  "nil group",
			group: nil,
			fn:    func() (any, error) { return struct{}{}, nil },
		},
		{
			name:  "nil function",
			group: &singleflight.Group{},
			fn:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableSingleflight(t)

			ictx := hooktest.NewMockHookContext()
			BeforeDo(ictx, tt.group, "key", tt.fn)
			_, ok := ictx.GetKeyData(enabledKey).(*doCallState)
			assert.False(t, ok)
			_, ok = ictx.GetParam(2).(func() (any, error))
			assert.False(t, ok)
		})
	}
}

func TestBeforeDoAllowsEmptyKey(t *testing.T) {
	enableSingleflight(t)
	reader := setupMetrics(t)

	ictx := hooktest.NewMockHookContext()
	fnCalled := false
	BeforeDo(ictx, &singleflight.Group{}, "", func() (any, error) {
		fnCalled = true
		return "value", nil
	})
	_, ok := ictx.GetKeyData(enabledKey).(*doCallState)
	require.True(t, ok)

	wrapped, ok := ictx.GetParam(2).(func() (any, error))
	require.True(t, ok)
	_, err := wrapped()
	require.NoError(t, err)
	assert.True(t, fnCalled)

	AfterDo(ictx, "value", nil, false)

	calls := counterPoints(t, reader, metricTotalCalls, unitCalls)
	require.Len(t, calls, 1)
	assert.Equal(t, int64(1), calls[0].Value)

	executions := counterPoints(t, reader, metricTotalExecutions, unitExecutions)
	require.Len(t, executions, 1)
	assert.Equal(t, int64(1), executions[0].Value)
}

func TestDoRecordsCallsAndExecutions(t *testing.T) {
	fnErr := errors.New("boom")

	tests := []struct {
		name           string
		execute        bool
		fnErr          error
		wantExecutions int64
	}{
		{
			name:           "leader succeeds",
			execute:        true,
			wantExecutions: 1,
		},
		{
			name:           "leader returns error",
			execute:        true,
			fnErr:          fnErr,
			wantExecutions: 1,
		},
		{
			name:           "duplicate succeeds",
			execute:        false,
			wantExecutions: 0,
		},
		{
			name:           "duplicate receives error",
			execute:        false,
			fnErr:          fnErr,
			wantExecutions: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableSingleflight(t)
			reader := setupMetrics(t)

			runDoHooks(t, tt.execute, tt.fnErr)

			wantAttrs := map[attribute.Key]attribute.Value{}
			if tt.fnErr != nil {
				wantAttrs[semconv.ErrorTypeKey] = semconv.ErrorType(tt.fnErr).Value
			}

			calls := counterPoints(t, reader, metricTotalCalls, unitCalls)
			require.Len(t, calls, 1)
			assert.Equal(t, int64(1), calls[0].Value)
			assert.Equal(t, wantAttrs, pointAttrs(calls[0]))

			executions := counterPoints(t, reader, metricTotalExecutions, unitExecutions)
			if tt.wantExecutions == 0 {
				assert.Empty(t, executions)
				return
			}
			require.Len(t, executions, 1)
			assert.Equal(t, tt.wantExecutions, executions[0].Value)
			assert.Equal(t, wantAttrs, pointAttrs(executions[0]))
		})
	}
}

func TestDoAggregatesCountsByErrorType(t *testing.T) {
	enableSingleflight(t)
	reader := setupMetrics(t)

	fnErr := errors.New("boom")
	runDoHooks(t, true, nil)
	runDoHooks(t, false, nil)
	runDoHooks(t, true, fnErr)
	runDoHooks(t, false, fnErr)

	errorType := semconv.ErrorType(fnErr).Value.AsString()
	assert.Equal(t, map[string]int64{
		"none":    2,
		errorType: 2,
	}, countByErrorType(counterPoints(t, reader, metricTotalCalls, unitCalls)))

	assert.Equal(t, map[string]int64{
		"none":    1,
		errorType: 1,
	}, countByErrorType(counterPoints(t, reader, metricTotalExecutions, unitExecutions)))
}

func TestDoRecordsNothingWhenDisabled(t *testing.T) {
	tests := []struct {
		name        string
		enabled     string
		disabled    string
		sdkDisabled string
	}{
		{
			name:    "not in enabled list",
			enabled: "another-instrumentation",
		},
		{
			name:     "disabled explicitly",
			disabled: instrumentationKey,
		},
		{
			name:        "sdk disabled",
			sdkDisabled: "true",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", tt.enabled)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", tt.disabled)
			t.Setenv("OTEL_SDK_DISABLED", tt.sdkDisabled)
			reader := setupMetrics(t)

			ictx := hooktest.NewMockHookContext()
			BeforeDo(ictx, &singleflight.Group{}, "key", func() (any, error) {
				return "value", nil
			})
			AfterDo(ictx, "value", nil, false)

			assert.Empty(t, counterPoints(t, reader, metricTotalCalls, unitCalls))
			assert.Empty(t, counterPoints(t, reader, metricTotalExecutions, unitExecutions))
		})
	}
}

func TestAfterDoWithoutBeforeRecordsNothing(t *testing.T) {
	enableSingleflight(t)
	reader := setupMetrics(t)

	ictx := hooktest.NewMockHookContext()
	AfterDo(ictx, "value", nil, false)
	assert.Empty(t, counterPoints(t, reader, metricTotalCalls, unitCalls))
	assert.Empty(t, counterPoints(t, reader, metricTotalExecutions, unitExecutions))

	ictx = hooktest.NewMockHookContext()
	ictx.SetKeyData(enabledKey, "not a state")
	AfterDo(ictx, "value", nil, false)
	assert.Empty(t, counterPoints(t, reader, metricTotalCalls, unitCalls))
	assert.Empty(t, counterPoints(t, reader, metricTotalExecutions, unitExecutions))
}

func TestAfterDoWithoutMetricsRecordsNothing(t *testing.T) {
	enableSingleflight(t)
	reader := setupMetrics(t)

	ictx := hooktest.NewMockHookContext()
	ictx.SetKeyData(enabledKey, &doCallState{executed: true})
	require.NotPanics(t, func() {
		AfterDo(ictx, "value", nil, false)
	})
	assert.Empty(t, counterPoints(t, reader, metricTotalCalls, unitCalls))
	assert.Empty(t, counterPoints(t, reader, metricTotalExecutions, unitExecutions))
}

func TestAfterDoUsesEnableStateFromBefore(t *testing.T) {
	enableSingleflight(t)
	reader := setupMetrics(t)

	ictx := hooktest.NewMockHookContext()
	BeforeDo(ictx, &singleflight.Group{}, "key", func() (any, error) {
		return "value", nil
	})
	wrapped, ok := ictx.GetParam(2).(func() (any, error))
	require.True(t, ok)
	_, err := wrapped()
	require.NoError(t, err)

	// Disabling the instrumentation mid-flight must not desync the pair.
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "another-instrumentation")
	AfterDo(ictx, "value", nil, false)

	calls := counterPoints(t, reader, metricTotalCalls, unitCalls)
	require.Len(t, calls, 1)
	assert.Equal(t, int64(1), calls[0].Value)

	executions := counterPoints(t, reader, metricTotalExecutions, unitExecutions)
	require.Len(t, executions, 1)
	assert.Equal(t, int64(1), executions[0].Value)
}
