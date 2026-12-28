// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semaphore

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"golang.org/x/sync/semaphore"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// setupMetrics points the acquire-wait histogram at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	initOnce = sync.Once{}
	acquireWait = nil
	t.Cleanup(func() {
		initOnce = sync.Once{}
		acquireWait = nil
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func enableSemaphore(t *testing.T) {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", instrumentationKey)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_SDK_DISABLED", "false")
}

// acquireWaitPoints returns the semaphore.acquire.wait data points recorded so
// far, failing the test if the metric does not match the contract.
func acquireWaitPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != instrumentationName {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != metricAcquireWait {
				continue
			}
			assert.Equal(t, "s", m.Unit)
			assert.Equal(t, "Time spent waiting to acquire semaphore capacity.", m.Description)
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "semaphore.acquire.wait must be a float64 histogram")
			for _, p := range h.DataPoints {
				assert.Equal(t, acquireWaitBucketBoundaries(), p.Bounds)
			}
			return h.DataPoints
		}
	}
	return nil
}

func pointAttrs(p metricdata.HistogramDataPoint[float64]) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range p.Attributes.ToSlice() {
		m[kv.Key] = kv.Value
	}
	return m
}

func TestSemaphoreEnabler(t *testing.T) {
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
		"go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/semaphore/otelcsemaphore",
		instrumentationName,
	)
	assert.Equal(t, "semaphore", instrumentationKey)
	assert.Equal(t, "semaphore.acquire.wait", metricAcquireWait)
}

func TestAcquireRecordsWait(t *testing.T) {
	tests := []struct {
		name       string
		acquireErr error
		wantAttrs  map[attribute.Key]attribute.Value
	}{
		{
			name:      "successful acquisition",
			wantAttrs: map[attribute.Key]attribute.Value{},
		},
		{
			name:       "failed acquisition when context is canceled",
			acquireErr: context.Canceled,
			wantAttrs: map[attribute.Key]attribute.Value{
				semconv.ErrorTypeKey: semconv.ErrorType(context.Canceled).Value,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableSemaphore(t)
			reader := setupMetrics(t)

			ictx := hooktest.NewMockHookContext()
			BeforeAcquire(ictx, semaphore.NewWeighted(1), context.Background(), 1)
			time.Sleep(2 * time.Millisecond)
			AfterAcquire(ictx, tt.acquireErr)

			points := acquireWaitPoints(t, reader)
			require.Len(t, points, 1)
			p := points[0]
			assert.Equal(t, uint64(1), p.Count)
			assert.GreaterOrEqual(t, p.Sum, 0.001,
				"the measurement must span the time between BeforeAcquire and AfterAcquire")
			assert.Equal(t, tt.wantAttrs, pointAttrs(p))
		})
	}
}

func TestBeforeAcquireSkipsInvalidCalls(t *testing.T) {
	tests := []struct {
		name string
		sem  *semaphore.Weighted
		ctx  context.Context
		n    int64
	}{
		{
			name: "nil semaphore",
			sem:  nil,
			ctx:  context.Background(),
			n:    1,
		},
		{
			name: "nil context",
			sem:  semaphore.NewWeighted(1),
			ctx:  nil,
			n:    1,
		},
		{
			name: "negative weight",
			sem:  semaphore.NewWeighted(1),
			ctx:  context.Background(),
			n:    -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableSemaphore(t)
			reader := setupMetrics(t)

			ictx := hooktest.NewMockHookContext()
			BeforeAcquire(ictx, tt.sem, tt.ctx, tt.n)
			time.Sleep(2 * time.Millisecond)
			AfterAcquire(ictx, nil)

			assert.Empty(t, acquireWaitPoints(t, reader),
				"a panicking Acquire must not record a wait measurement")
		})
	}
}

func TestAcquireRecordsGroupedByErrorType(t *testing.T) {
	enableSemaphore(t)
	reader := setupMetrics(t)

	sem := semaphore.NewWeighted(1)
	record := func(err error) {
		ictx := hooktest.NewMockHookContext()
		BeforeAcquire(ictx, sem, context.Background(), 1)
		AfterAcquire(ictx, err)
	}
	record(nil)
	record(nil)
	record(context.Canceled)

	noErrorType := "none"
	counts := map[string]uint64{}
	for _, p := range acquireWaitPoints(t, reader) {
		a := pointAttrs(p)
		errorType := noErrorType
		if v, ok := a[semconv.ErrorTypeKey]; ok {
			errorType = v.AsString()
		}
		counts[errorType] += p.Count
	}
	assert.Equal(t, map[string]uint64{
		noErrorType: 2,
		semconv.ErrorType(context.Canceled).Value.AsString(): 1,
	}, counts)
}

func TestAcquireRecordsNothingWhenDisabled(t *testing.T) {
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
			BeforeAcquire(ictx, semaphore.NewWeighted(1), context.Background(), 1)
			AfterAcquire(ictx, nil)

			assert.Empty(t, acquireWaitPoints(t, reader))
		})
	}
}

func TestAfterAcquireWithoutBeforeRecordsNothing(t *testing.T) {
	enableSemaphore(t)
	reader := setupMetrics(t)

	// No BeforeAcquire call.
	ictx := hooktest.NewMockHookContext()
	AfterAcquire(ictx, nil)
	assert.Empty(t, acquireWaitPoints(t, reader))

	// Enabled marker without a start timestamp.
	ictx = hooktest.NewMockHookContext()
	ictx.SetKeyData(enabledKey, true)
	AfterAcquire(ictx, nil)
	assert.Empty(t, acquireWaitPoints(t, reader))
}

func TestAfterAcquireWithoutHistogramRecordsNothing(t *testing.T) {
	enableSemaphore(t)
	reader := setupMetrics(t)

	// Set the keys without calling BeforeAcquire, so the histogram stays nil.
	ictx := hooktest.NewMockHookContext()
	ictx.SetKeyData(enabledKey, true)
	ictx.SetKeyData(startKey, time.Now())
	ictx.SetKeyData(ctxKey, context.Background())

	require.NotPanics(t, func() {
		AfterAcquire(ictx, nil)
	})
	assert.Empty(t, acquireWaitPoints(t, reader))
}

func TestAfterAcquireFallsBackToBackgroundContext(t *testing.T) {
	tests := []struct {
		name   string
		setCtx bool
		ctx    any
	}{
		{
			name: "missing context key",
		},
		{
			name:   "nil context",
			setCtx: true,
			ctx:    nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			enableSemaphore(t)
			reader := setupMetrics(t)
			initMetrics()

			ictx := hooktest.NewMockHookContext()
			ictx.SetKeyData(enabledKey, true)
			ictx.SetKeyData(startKey, time.Now())
			if tt.setCtx {
				ictx.SetKeyData(ctxKey, tt.ctx)
			}

			require.NotPanics(t, func() {
				AfterAcquire(ictx, nil)
			})

			points := acquireWaitPoints(t, reader)
			require.Len(t, points, 1)
			assert.Equal(t, uint64(1), points[0].Count)
			assert.Empty(t, pointAttrs(points[0]))
		})
	}
}

func TestAfterAcquireUsesEnableStateFromBefore(t *testing.T) {
	enableSemaphore(t)
	reader := setupMetrics(t)

	ictx := hooktest.NewMockHookContext()
	BeforeAcquire(ictx, semaphore.NewWeighted(1), context.Background(), 1)
	// Disabling the instrumentation mid-flight must not desync the pair.
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "another-instrumentation")
	AfterAcquire(ictx, nil)

	points := acquireWaitPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
}
