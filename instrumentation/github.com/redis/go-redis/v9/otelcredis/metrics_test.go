// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v9

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// setupMetrics enables the instrumentation and points the duration histogram
// at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")
	initOnce = sync.Once{}
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	durationOnce = sync.Once{}
	duration = nil
	t.Cleanup(func() {
		durationOnce = sync.Once{}
		duration = nil
		initOnce = sync.Once{}
		_ = mp.Shutdown(context.Background())
	})
	return reader
}

// durationPoints returns the db.client.operation.duration data points
// recorded so far, failing the test if the histogram does not match the
// semantic conventions.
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
				assert.Equal(t, operationDurationBuckets(), p.Bounds)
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

func hasKey(m map[attribute.Key]attribute.Value, key attribute.Key) bool {
	_, ok := m[key]
	return ok
}

func spanAttr(span sdktrace.ReadOnlySpan, key attribute.Key) attribute.Value {
	for _, kv := range span.Attributes() {
		if kv.Key == key {
			return kv.Value
		}
	}
	return attribute.Value{}
}

// runPipeline runs cmds through the pipeline hook, with next returning err.
func runPipeline(o *otelRedisHook, cmds []redis.Cmder, err error) error {
	pipeline := o.ProcessPipelineHook(func(context.Context, []redis.Cmder) error { return err })
	return pipeline(context.Background(), cmds)
}

func TestCommandRecordsDuration(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	process := o.ProcessHook(func(context.Context, redis.Cmder) error { return nil })

	require.NoError(t, process(context.Background(), redis.NewCmd(context.Background(), "get", "mykey")))
	require.NoError(t, process(context.Background(), redis.NewCmd(context.Background(), "get", "other")))

	points := durationPoints(t, reader)
	require.Len(t, points, 1, "commands with the same attributes share a data point")
	p := points[0]
	assert.Equal(t, uint64(2), p.Count)

	assert.Equal(t, map[attribute.Key]attribute.Value{
		"db.system.name":    attribute.StringValue("redis"),
		"db.operation.name": attribute.StringValue("get"),
		"server.address":    attribute.StringValue("localhost"),
		"server.port":       attribute.IntValue(6379),
	}, pointAttrs(p), "db.query.text and network.transport are left out")
}

func TestCommandNilIsNotAFailure(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	process := o.ProcessHook(func(context.Context, redis.Cmder) error { return redis.Nil })

	err := process(context.Background(), redis.NewCmd(context.Background(), "get", "missing"))
	require.ErrorIs(t, err, redis.Nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.NotContains(t, pointAttrs(points[0]), attribute.Key("error.type"))
}

func TestFailedCommandRecordsErrorType(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	process := o.ProcessHook(func(context.Context, redis.Cmder) error {
		return errors.New("ERR unknown command 'bogus', with args beginning with: 'secret'")
	})

	require.Error(t, process(context.Background(), redis.NewCmd(context.Background(), "bogus", "secret")))

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	require.Contains(t, a, attribute.Key("error.type"))

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, spanAttr(spans[0], "error.type"), a["error.type"], "error.type is set as on the span")
}

func TestPipelineRecordsDurationOnce(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	ctx := context.Background()

	cmds := []redis.Cmder{
		redis.NewCmd(ctx, "set", "a", "1"),
		redis.NewCmd(ctx, "get", "a"),
		redis.NewCmd(ctx, "incr", "n"),
	}
	require.NoError(t, runPipeline(o, cmds, nil))

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count, "a pipeline is one measurement, not one per command")
	a := pointAttrs(points[0])
	assert.Equal(t, "pipeline", a["db.operation.name"].AsString())
	assert.NotContains(t, a, attribute.Key("error.type"))
}

func TestPipelineFailureRecordsErrorType(t *testing.T) {
	sr := setupTestTracer(t)
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	ctx := context.Background()

	// A cache miss only: the pipeline did not fail.
	miss := redis.NewCmd(ctx, "get", "missing")
	miss.SetErr(redis.Nil)
	require.ErrorIs(t, runPipeline(o, []redis.Cmder{miss}, redis.Nil), redis.Nil)

	// go-redis returns the first command error, here the cache miss, so the
	// later failure has to come from the commands.
	first := redis.NewCmd(ctx, "get", "missing")
	first.SetErr(redis.Nil)
	failed := redis.NewCmd(ctx, "incr", "text")
	failed.SetErr(errors.New("ERR value is not an integer or out of range"))
	require.ErrorIs(t, runPipeline(o, []redis.Cmder{first, failed}, redis.Nil), redis.Nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 2)
	var withError []map[attribute.Key]attribute.Value
	for _, p := range points {
		if a := pointAttrs(p); hasKey(a, "error.type") {
			withError = append(withError, a)
		}
	}
	require.Len(t, withError, 1, "only the pipeline with a real failure records error.type")

	spans := sr.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, spanAttr(spans[1], "error.type"), withError[0]["error.type"],
		"error.type is set as on the span")
}

func TestDurationRecordedWhenNotSampled(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	reader := setupMetrics(t)
	o := newOtelRedisHook("localhost:6379", "tcp")
	ctx := context.Background()

	process := o.ProcessHook(func(context.Context, redis.Cmder) error { return nil })
	require.NoError(t, process(ctx, redis.NewCmd(ctx, "get", "mykey")))

	first := redis.NewCmd(ctx, "get", "missing")
	first.SetErr(redis.Nil)
	failed := redis.NewCmd(ctx, "incr", "text")
	failed.SetErr(errors.New("ERR value is not an integer or out of range"))
	require.ErrorIs(t, runPipeline(o, []redis.Cmder{first, failed}, redis.Nil), redis.Nil)

	assert.Empty(t, sr.Ended(), "no span is sampled")
	byOp := map[string]map[attribute.Key]attribute.Value{}
	for _, p := range durationPoints(t, reader) {
		a := pointAttrs(p)
		byOp[a["db.operation.name"].AsString()] = a
	}
	require.Contains(t, byOp, "get", "an unsampled command is measured")
	require.Contains(t, byOp, "pipeline", "an unsampled pipeline is measured")
	assert.Contains(t, byOp["pipeline"], attribute.Key("error.type"),
		"a failed pipeline is measured as failed without a sampled span")
}

func TestDisabledRecordsNoDuration(t *testing.T) {
	setupTestTracer(t)
	reader := setupMetrics(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "redis")
	o := newOtelRedisHook("localhost:6379", "tcp")
	ctx := context.Background()

	process := o.ProcessHook(func(context.Context, redis.Cmder) error { return nil })
	require.NoError(t, process(ctx, redis.NewCmd(ctx, "get", "mykey")))
	require.NoError(t, runPipeline(o, []redis.Cmder{redis.NewCmd(ctx, "get", "a")}, nil))

	assert.Empty(t, durationPoints(t, reader))
}
