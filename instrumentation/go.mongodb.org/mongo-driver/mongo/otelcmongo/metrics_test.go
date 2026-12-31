// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// setupTestMeter installs a meter provider the test can read.
func setupTestMeter(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(mp)
	t.Cleanup(func() {
		otel.SetMeterProvider(prev)
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "db.client.operation.duration" {
				continue
			}
			assert.Equal(t, instrumentationName, sm.Scope.Name)
			assert.Equal(t, "s", m.Unit)
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "db.client.operation.duration must be a float64 histogram")
			return h.DataPoints
		}
	}
	return nil
}

// injectedMonitor runs BeforeNewClient and returns the monitor the client gets.
func injectedMonitor(t *testing.T, opts ...*options.ClientOptions) *event.CommandMonitor {
	t.Helper()
	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx, opts...)
	newOpts, ok := ictx.GetParam(0).([]*options.ClientOptions)
	require.True(t, ok)
	m := options.MergeClientOptions(newOpts...).Monitor
	require.NotNil(t, m)
	return m
}

func finished(name string, d time.Duration) event.CommandFinishedEvent {
	return event.CommandFinishedEvent{
		CommandName:  name,
		DatabaseName: "shop",
		ConnectionID: "mongo.internal:27018[-4]",
		RequestID:    7,
		Duration:     d,
	}
}

func TestDuration_Succeeded(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "mongodb")
	reader := setupTestMeter(t)
	m := injectedMonitor(t)

	m.Started(context.Background(), &event.CommandStartedEvent{
		CommandName: "find", DatabaseName: "shop", ConnectionID: "mongo.internal:27018[-4]", RequestID: 7,
	})
	m.Succeeded(context.Background(), &event.CommandSucceededEvent{
		CommandFinishedEvent: finished("find", 30*time.Millisecond),
	})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
	assert.InDelta(t, 0.03, points[0].Sum, 1e-9, "the duration must come from the event")
	assert.Equal(t, operationDurationBuckets(), points[0].Bounds)
	assert.Equal(t, attribute.NewSet(
		attribute.String("db.system.name", "mongodb"),
		attribute.String("db.operation.name", "find"),
		attribute.String("db.namespace", "shop"),
		attribute.String("network.peer.address", "mongo.internal"),
		attribute.Int("network.peer.port", 27018),
		attribute.String("network.transport", "tcp"),
	), points[0].Attributes)
}

func TestDuration_Failed(t *testing.T) {
	tests := []struct {
		name    string
		failure string
		want    string
	}{
		{name: "server error with code name", failure: "(NamespaceNotFound) ns not found", want: "NamespaceNotFound"},
		{name: "error without code name", failure: "connection(localhost:27017[-1]) incomplete read", want: "_OTHER"},
		{name: "text in brackets is not a code name", failure: "(bad name) something", want: "_OTHER"},
		{name: "empty", failure: "", want: "_OTHER"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "mongodb")
			reader := setupTestMeter(t)
			m := injectedMonitor(t)

			m.Failed(context.Background(), &event.CommandFailedEvent{
				CommandFinishedEvent: finished("insert", 2*time.Second),
				Failure:              tt.failure,
			})

			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			assert.InDelta(t, 2.0, points[0].Sum, 1e-9)
			assert.Equal(t, attribute.NewSet(
				attribute.String("db.system.name", "mongodb"),
				attribute.String("db.operation.name", "insert"),
				attribute.String("network.peer.address", "mongo.internal"),
				attribute.Int("network.peer.port", 27018),
				attribute.String("network.transport", "tcp"),
				attribute.String("error.type", tt.want),
			), points[0].Attributes)
		})
	}
}

func TestDuration_KeepsTheCallersContext(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "mongodb")
	reader := setupTestMeter(t)
	m := injectedMonitor(t)

	tp := sdktrace.NewTracerProvider()
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	ctx, span := tp.Tracer("test").Start(context.Background(), "operation")
	m.Succeeded(ctx, &event.CommandSucceededEvent{CommandFinishedEvent: finished("find", time.Millisecond)})
	span.End()

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	require.NotEmpty(t, points[0].Exemplars, "the measurement must be recorded with the operation's context")
	sc := trace.SpanContextFromContext(ctx)
	traceID, spanID := sc.TraceID(), sc.SpanID()
	assert.Equal(t, traceID[:], points[0].Exemplars[0].TraceID)
	assert.Equal(t, spanID[:], points[0].Exemplars[0].SpanID)
}

func TestDuration_UserMonitorStillFires(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "mongodb")
	reader := setupTestMeter(t)
	var userSucceeded bool
	m := injectedMonitor(t, options.Client().SetMonitor(&event.CommandMonitor{
		Succeeded: func(context.Context, *event.CommandSucceededEvent) { userSucceeded = true },
	}))

	m.Succeeded(context.Background(), &event.CommandSucceededEvent{
		CommandFinishedEvent: finished("find", time.Millisecond),
	})

	assert.True(t, userSucceeded)
	assert.Len(t, durationPoints(t, reader), 1)
}

func TestDuration_Disabled(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "mongodb")
	reader := setupTestMeter(t)
	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)

	assert.Nil(t, ictx.GetParam(0), "no monitor is injected when the instrumentation is disabled")
	assert.Empty(t, durationPoints(t, reader))
}

func TestPeerInfo(t *testing.T) {
	tests := []struct {
		id   string
		host string
		port int
	}{
		{"localhost:27017[-1]", "localhost", 27017},
		{"10.0.0.5:27018[-12]", "10.0.0.5", 27018},
		{"[::1]:27019[-2]", "::1", 27019},
		{"mongo.internal[-3]", "mongo.internal", 27017},
		{"mongo.internal:0[-3]", "mongo.internal", 27017},
	}
	for _, tt := range tests {
		host, port := peerInfo(tt.id)
		assert.Equal(t, tt.host, host, tt.id)
		assert.Equal(t, tt.port, port, tt.id)
	}
}
