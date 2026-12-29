// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package gocql

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	gocql "github.com/apache/cassandra-gocql-driver/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"

	gocqlsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql/semconv"
)

func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "gocql")
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	durationOnce = sync.Once{}
	duration = dbconv.ClientOperationDuration{}
	t.Cleanup(func() {
		durationOnce = sync.Once{}
		duration = dbconv.ClientOperationDuration{}
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

func durationPoints(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.HistogramDataPoint[float64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != instrumentationName {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != "db.client.operation.duration" {
				continue
			}
			assert.Equal(t, "s", m.Unit)
			assert.Equal(t, "Duration of database client operations.", m.Description)
			h, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "db.client.operation.duration must be a float64 histogram")
			for _, p := range h.DataPoints {
				assert.Equal(t, gocqlsemconv.OperationDurationBuckets(), p.Bounds)
			}
			return h.DataPoints
		}
	}
	return nil
}

func pointAttrs(p metricdata.HistogramDataPoint[float64]) map[attribute.Key]attribute.Value {
	m := make(map[attribute.Key]attribute.Value, p.Attributes.Len())
	for _, kv := range p.Attributes.ToSlice() {
		m[kv.Key] = kv.Value
	}
	return m
}

func TestObserveQueryRecordsDuration(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)

	obs := newOtelObserver(nil, nil, nil)
	obs.tracer = tp.Tracer(instrumentationName)

	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	obs.ObserveQuery(context.Background(), gocql.ObservedQuery{
		Keyspace:  "app_ks",
		Statement: "SELECT name FROM users WHERE id = 1",
		Start:     start,
		End:       start.Add(25 * time.Millisecond),
	})
	obs.ObserveQuery(context.Background(), gocql.ObservedQuery{
		Keyspace:  "app_ks",
		Statement: "SELECT name FROM users WHERE id = 2",
		Start:     start,
		End:       start.Add(15 * time.Millisecond),
	})

	points := durationPoints(t, reader)
	require.Len(t, points, 1, "queries with bounded attributes share a data point")
	p := points[0]
	assert.Equal(t, uint64(2), p.Count)
	assert.InDelta(t, 0.040, p.Sum, 1e-6)
	assert.Equal(t, map[attribute.Key]attribute.Value{
		"db.system.name":    attribute.StringValue("cassandra"),
		"db.operation.name": attribute.StringValue("SELECT"),
		"db.namespace":      attribute.StringValue("app_ks"),
	}, pointAttrs(p))
}

func TestObserveBatchRecordsDurationOnce(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)

	obs := newOtelObserver(nil, nil, nil)
	obs.tracer = tp.Tracer(instrumentationName)

	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	obs.ObserveBatch(context.Background(), gocql.ObservedBatch{
		Keyspace:   "batch_ks",
		Statements: []string{"INSERT INTO a VALUES (1)", "UPDATE b SET x = 2"},
		Start:      start,
		End:        start.Add(30 * time.Millisecond),
	})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
	assert.InDelta(t, 0.030, points[0].Sum, 1e-6)
	assert.Equal(t, map[attribute.Key]attribute.Value{
		"db.system.name":    attribute.StringValue("cassandra"),
		"db.operation.name": attribute.StringValue("BATCH"),
		"db.namespace":      attribute.StringValue("batch_ks"),
	}, pointAttrs(points[0]))
}

func TestObserveConnectAndErrorType(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)

	obs := newOtelObserver(nil, nil, nil)
	obs.tracer = tp.Tracer(instrumentationName)

	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	obs.ObserveConnect(gocql.ObservedConnect{
		Start: start,
		End:   start.Add(5 * time.Millisecond),
		Err:   errors.New("dial tcp: connection refused"),
	})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	assert.Equal(t, "CONNECT", a["db.operation.name"].AsString())
	assert.Equal(t, "*errors.errorString", a["error.type"].AsString())

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, spanErrorType(spans[0]), a["error.type"].AsString())
}

func TestNegativeDurationClampedToZero(t *testing.T) {
	reader := setupMetrics(t)
	start := time.Date(2026, 12, 24, 12, 0, 1, 0, time.UTC)
	recordDuration(
		context.Background(),
		start,
		start.Add(-10*time.Millisecond),
		gocqlsemconv.QueryClientMetricAttrs(gocqlsemconv.QueryRequest{}),
		nil,
	)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
	assert.Zero(t, points[0].Sum)
	assert.Equal(t, map[attribute.Key]attribute.Value{
		"db.system.name": attribute.StringValue("cassandra"),
	}, pointAttrs(points[0]))
}

func TestDurationRecordedWhenNotSampled(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)

	obs := newOtelObserver(nil, nil, nil)
	obs.tracer = tp.Tracer(instrumentationName)

	start := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	obs.ObserveQuery(context.Background(), gocql.ObservedQuery{
		Statement: "INSERT INTO users (id) VALUES (1)",
		Start:     start,
		End:       start.Add(10 * time.Millisecond),
		Err:       errors.New("write timeout"),
	})
	obs.ObserveBatch(context.Background(), gocql.ObservedBatch{
		Statements: []string{"INSERT INTO users (id) VALUES (2)"},
		Start:      start,
		End:        start.Add(12 * time.Millisecond),
	})
	obs.ObserveConnect(gocql.ObservedConnect{
		Start: start,
		End:   start.Add(4 * time.Millisecond),
	})

	assert.Empty(t, sr.Ended(), "no span should be sampled")
	byOp := map[string]map[attribute.Key]attribute.Value{}
	for _, p := range durationPoints(t, reader) {
		a := pointAttrs(p)
		byOp[a["db.operation.name"].AsString()] = a
	}
	require.Contains(t, byOp, "INSERT")
	require.Contains(t, byOp, "BATCH")
	require.Contains(t, byOp, "CONNECT")
	assert.Equal(t, "*errors.errorString", byOp["INSERT"]["error.type"].AsString())
}

func TestDisabledRecordsNoDuration(t *testing.T) {
	reader := setupMetrics(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "gocql")

	obs := newOtelObserver(nil, nil, nil)
	obs.ObserveQuery(context.Background(), gocql.ObservedQuery{Statement: "SELECT 1"})
	obs.ObserveBatch(context.Background(), gocql.ObservedBatch{Statements: []string{"SELECT 1"}})
	obs.ObserveConnect(gocql.ObservedConnect{})

	assert.Empty(t, durationPoints(t, reader))
}
