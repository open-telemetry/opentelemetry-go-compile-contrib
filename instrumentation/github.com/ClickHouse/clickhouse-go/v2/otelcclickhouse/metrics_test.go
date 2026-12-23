// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"errors"
	"sync"
	"testing"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// setupMetrics points the duration histogram at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	durationOnce = sync.Once{}
	t.Cleanup(func() {
		durationOnce = sync.Once{}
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

func TestQueryRecordsDuration(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)

	ictx := newMockHookContext()
	BeforeQuery(ictx, newConn(), context.Background(), "SELECT count() FROM events WHERE id = ?", 1)
	AfterQuery(ictx, nil, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	p := points[0]
	assert.Equal(t, uint64(1), p.Count)
	assert.GreaterOrEqual(t, p.Sum, 0.0)
	assert.Equal(t, []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}, p.Bounds)
	assert.Equal(t, map[attribute.Key]attribute.Value{
		"db.system.name":    attribute.StringValue("clickhouse"),
		"db.operation.name": attribute.StringValue("SELECT"),
		"db.namespace":      attribute.StringValue("analytics"),
		"server.address":    attribute.StringValue("ch.example"),
		"server.port":       attribute.Int64Value(9000),
	}, pointAttrs(p), "the metric carries no db.query.text")
}

func TestQueryDurationExcludesReadingRows(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)

	rows := query(context.Background(), t, "SELECT id FROM events")
	next(rows, true)
	next(rows, false)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count, "reading the rows adds no measurement")
}

func TestSelectRecordsDurationOnce(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)
	conn := newConn()

	sel := newMockHookContext()
	BeforeSelect(sel, conn, context.Background(), &[]string{}, "SELECT name FROM users")
	selectCtx, ok := sel.GetParam(ctxParamIndex).(context.Context)
	require.True(t, ok)

	// Select calls Query with the context it was given.
	q := newMockHookContext()
	BeforeQuery(q, conn, selectCtx, "SELECT name FROM users")
	AfterQuery(q, &fakeRows{}, nil)
	AfterSelect(sel, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count, "the Query inside Select is not timed again")
	assert.Equal(t, "SELECT", pointAttrs(points[0])["db.operation.name"].AsString())
}

func TestFailedCallsRecordDuration(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)
	conn := newConn()

	q := newMockHookContext()
	BeforeQuery(q, conn, context.Background(), "SELECT * FROM missing")
	AfterQuery(q, nil, &ch.Exception{Code: 60, Message: "Table analytics.missing does not exist"})

	sel := newMockHookContext()
	BeforeSelect(sel, conn, context.Background(), &[]string{}, "SELECT name FROM users")
	AfterSelect(sel, errors.New("connection reset"))

	points := durationPoints(t, reader)
	require.Len(t, points, 2)
	byType := map[string]map[attribute.Key]attribute.Value{}
	for _, p := range points {
		assert.Equal(t, uint64(1), p.Count)
		a := pointAttrs(p)
		byType[a["error.type"].AsString()] = a
	}

	require.Contains(t, byType, "60", "a server exception is recorded with its code")
	assert.Equal(t, "60", byType["60"]["db.response.status_code"].AsString())

	require.Contains(t, byType, "_OTHER", "a client error is recorded as _OTHER")
	_, hasStatus := byType["_OTHER"]["db.response.status_code"]
	assert.False(t, hasStatus)
}

func TestDurationRecordedWhenNotSampled(t *testing.T) {
	setup(t)
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	))
	reader := setupMetrics(t)
	conn := newConn()

	q := newMockHookContext()
	BeforeQuery(q, conn, context.Background(), "SELECT 1")
	AfterQuery(q, nil, nil)

	sel := newMockHookContext()
	BeforeSelect(sel, conn, context.Background(), &[]string{}, "SELECT 2")
	AfterSelect(sel, nil)

	assert.Empty(t, sr.Ended(), "no span is sampled")
	points := durationPoints(t, reader)
	require.Len(t, points, 1, "both calls share the same attributes")
	assert.Equal(t, uint64(2), points[0].Count)
}

func TestOtherCallsRecordDuration(t *testing.T) {
	for _, tt := range []struct {
		name string
		op   string
		run  func(conn *fakeConn)
	}{
		{
			name: "QueryRow",
			op:   "SELECT",
			run: func(conn *fakeConn) {
				ictx := newMockHookContext()
				BeforeQueryRow(ictx, conn, context.Background(), "SELECT 1")
				AfterQueryRow(ictx, errRow{})
			},
		},
		{
			name: "Exec",
			op:   "INSERT",
			run: func(conn *fakeConn) {
				ictx := newMockHookContext()
				BeforeExec(ictx, conn, context.Background(), "INSERT INTO events VALUES (1)")
				AfterExec(ictx, nil)
			},
		},
		{
			name: "AsyncInsert",
			op:   "INSERT",
			run: func(conn *fakeConn) {
				ictx := newMockHookContext()
				BeforeAsyncInsert(ictx, conn, context.Background(), "INSERT INTO events VALUES (1)", true)
				AfterAsyncInsert(ictx, nil)
			},
		},
		{
			name: "Ping",
			op:   "PING",
			run: func(conn *fakeConn) {
				ictx := newMockHookContext()
				BeforePing(ictx, conn, context.Background())
				AfterPing(ictx, nil)
			},
		},
		{
			name: "PrepareBatch",
			op:   "INSERT",
			run: func(conn *fakeConn) {
				ictx := newMockHookContext()
				BeforePrepareBatch(ictx, conn, context.Background(), "INSERT INTO events")
				AfterPrepareBatch(ictx, nil, nil)
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			reader := setupMetrics(t)

			tt.run(newConn())

			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			assert.Equal(t, uint64(1), points[0].Count)
			a := pointAttrs(points[0])
			assert.Equal(t, "clickhouse", a["db.system.name"].AsString())
			assert.Equal(t, tt.op, a["db.operation.name"].AsString())
			assert.Equal(t, "ch.example", a["server.address"].AsString())
			_, hasQuery := a["db.query.text"]
			assert.False(t, hasQuery, "the metric does not carry db.query.text")
			_, hasErr := a["error.type"]
			assert.False(t, hasErr)
		})
	}
}

func TestBatchSendRecordsDuration(t *testing.T) {
	setup(t)
	conn := newConn()

	prep := newMockHookContext()
	BeforePrepareBatch(prep, conn, context.Background(), "INSERT INTO events")
	batchCtx, ok := prep.GetParam(ctxParamIndex).(context.Context)
	require.True(t, ok, "BeforePrepareBatch must replace the context parameter")
	AfterPrepareBatch(prep, nil, nil)

	// Measure the Send alone.
	reader := setupMetrics(t)
	send := newMockHookContext()
	BeforeBatchSend(send, &fakeBatch{ctx: batchCtx})
	AfterBatchSend(send, nil)

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
	assert.Equal(t, "INSERT", pointAttrs(points[0])["db.operation.name"].AsString())
}

func TestBatchNotPreparedOnNativeConnRecordsNoDuration(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)

	send := newMockHookContext()
	BeforeBatchSend(send, &fakeBatch{ctx: context.Background()})
	AfterBatchSend(send, nil)

	assert.Empty(t, durationPoints(t, reader))
}

func TestOtherFailedCallsRecordDuration(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)
	conn := newConn()

	exec := newMockHookContext()
	BeforeExec(exec, conn, context.Background(), "INSERT INTO missing VALUES (1)")
	AfterExec(exec, &ch.Exception{Code: 60, Message: "Table analytics.missing does not exist"})

	row := newMockHookContext()
	BeforeQueryRow(row, conn, context.Background(), "SELECT 1")
	AfterQueryRow(row, errRow{err: errors.New("connection reset")})

	points := durationPoints(t, reader)
	require.Len(t, points, 2)
	byType := map[string]map[attribute.Key]attribute.Value{}
	for _, p := range points {
		assert.Equal(t, uint64(1), p.Count)
		a := pointAttrs(p)
		byType[a["error.type"].AsString()] = a
	}

	require.Contains(t, byType, "60", "a server exception is recorded with its code")
	assert.Equal(t, "INSERT", byType["60"]["db.operation.name"].AsString())
	assert.Equal(t, "60", byType["60"]["db.response.status_code"].AsString())

	require.Contains(t, byType, "_OTHER", "a client error is recorded as _OTHER")
	assert.Equal(t, "SELECT", byType["_OTHER"]["db.operation.name"].AsString())
}

func TestOtherCallsRecordDurationWhenNotSampled(t *testing.T) {
	setup(t)
	sr := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	))
	reader := setupMetrics(t)

	exec := newMockHookContext()
	BeforeExec(exec, newConn(), context.Background(), "INSERT INTO events VALUES (1)")
	AfterExec(exec, nil)

	assert.Empty(t, sr.Ended(), "no span is sampled")
	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.Equal(t, uint64(1), points[0].Count)
}

func TestAfterHooksIgnoreTypedNilData(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)

	for _, data := range []any{(*call)(nil), (*queryCall)(nil), (*selectCall)(nil)} {
		ictx := newMockHookContext()
		ictx.SetData(data)
		assert.NotPanics(t, func() {
			AfterQuery(ictx, nil, nil)
			AfterSelect(ictx, nil)
			AfterExec(ictx, nil)
			AfterBatchSend(ictx, nil)
		}, "%T", data)
	}

	assert.Empty(t, durationPoints(t, reader))
}

func TestDisabledRecordsNoDuration(t *testing.T) {
	setup(t)
	reader := setupMetrics(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "clickhouse")
	conn := newConn()

	q := newMockHookContext()
	BeforeQuery(q, conn, context.Background(), "SELECT 1")
	AfterQuery(q, nil, nil)

	sel := newMockHookContext()
	BeforeSelect(sel, conn, context.Background(), &[]string{}, "SELECT 1")
	AfterSelect(sel, nil)

	exec := newMockHookContext()
	BeforeExec(exec, conn, context.Background(), "INSERT INTO events VALUES (1)")
	AfterExec(exec, nil)

	assert.Empty(t, durationPoints(t, reader))
}
