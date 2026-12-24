// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pgx

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

// setupMetrics points the duration histogram at a fresh meter provider.
func setupMetrics(t *testing.T) *sdkmetric.ManualReader {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	otel.SetMeterProvider(mp)
	durationOnce = sync.Once{}
	duration = nil
	t.Cleanup(func() {
		durationOnce = sync.Once{}
		duration = nil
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

// mockConn returns a connection to the in-process mock server, for a tracer
// that reads the connection's configuration.
func mockConn(t *testing.T) *pgx.Conn {
	t.Helper()
	cfg, err := pgx.ParseConfig("postgres://testuser:testpass@db.example:5433/testdb?sslmode=disable")
	require.NoError(t, err)
	// The host name only labels the measurement: nothing is resolved.
	cfg.LookupFunc = func(_ context.Context, host string) ([]string, error) {
		return []string{host}, nil
	}
	cfg.DialFunc = func(_ context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		go handleMockPostgresConn(server)
		return client, nil
	}
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestCallsRecordDuration(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")

	for _, tt := range []struct {
		name string
		op   string
		run  func(tr *tracer, conn *pgx.Conn)
	}{
		{
			name: "Query",
			op:   "SELECT",
			run: func(tr *tracer, conn *pgx.Conn) {
				ctx := tr.TraceQueryStart(context.Background(), conn, pgx.TraceQueryStartData{SQL: "SELECT * FROM users WHERE id = $1"})
				tr.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
			},
		},
		{
			name: "Batch",
			op:   "BATCH",
			run: func(tr *tracer, conn *pgx.Conn) {
				ctx := tr.TraceBatchStart(context.Background(), conn, pgx.TraceBatchStartData{})
				tr.TraceBatchQuery(ctx, conn, pgx.TraceBatchQueryData{SQL: "INSERT INTO items VALUES (1)"})
				tr.TraceBatchQuery(ctx, conn, pgx.TraceBatchQueryData{SQL: "INSERT INTO items VALUES (2)"})
				tr.TraceBatchEnd(ctx, conn, pgx.TraceBatchEndData{})
			},
		},
		{
			name: "CopyFrom",
			op:   "COPY",
			run: func(tr *tracer, conn *pgx.Conn) {
				ctx := tr.TraceCopyFromStart(context.Background(), conn, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}})
				tr.TraceCopyFromEnd(ctx, conn, pgx.TraceCopyFromEndData{})
			},
		},
		{
			name: "Prepare",
			op:   "PREPARE",
			run: func(tr *tracer, conn *pgx.Conn) {
				ctx := tr.TracePrepareStart(context.Background(), conn, pgx.TracePrepareStartData{SQL: "SELECT 1"})
				tr.TracePrepareEnd(ctx, conn, pgx.TracePrepareEndData{})
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn := mockConn(t)
			_, tr := setupTestTracer(t)
			reader := setupMetrics(t)

			tt.run(tr, conn)

			points := durationPoints(t, reader)
			require.Len(t, points, 1)
			assert.Equal(t, uint64(1), points[0].Count, "a batch is measured once, not per query")
			a := pointAttrs(points[0])
			assert.Equal(t, "postgresql", a["db.system.name"].AsString())
			assert.Equal(t, tt.op, a["db.operation.name"].AsString())
			assert.Equal(t, "testdb", a["db.namespace"].AsString())
			assert.Equal(t, "db.example", a["server.address"].AsString())
			assert.Equal(t, int64(5433), a["server.port"].AsInt64())
			for _, key := range []attribute.Key{"db.query.text", "db.collection.name", "network.transport", "error.type"} {
				assert.NotContains(t, a, key)
			}
		})
	}
}

func TestQueryWithoutConnRecordsSystemName(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	_, tr := setupTestTracer(t)
	reader := setupMetrics(t)

	// No connection and no operation name: db.system.name is still set.
	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	assert.Equal(t, "postgresql", a["db.system.name"].AsString())
	assert.NotContains(t, a, attribute.Key("db.operation.name"))
}

func TestFailedCallsRecordDuration(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	_, tr := setupTestTracer(t)
	reader := setupMetrics(t)

	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT * FROM missing"})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: &pgconn.PgError{Code: "42P01"}})

	ctx = tr.TracePrepareStart(context.Background(), nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
	tr.TracePrepareEnd(ctx, nil, pgx.TracePrepareEndData{Err: errors.New("connection reset")})

	points := durationPoints(t, reader)
	require.Len(t, points, 2)
	byType := map[string]map[attribute.Key]attribute.Value{}
	for _, p := range points {
		assert.Equal(t, uint64(1), p.Count)
		a := pointAttrs(p)
		byType[a["error.type"].AsString()] = a
	}

	require.Contains(t, byType, "42P01", "a PostgreSQL error is recorded with its SQLSTATE")
	assert.Equal(t, "SELECT", byType["42P01"]["db.operation.name"].AsString())
	assert.Equal(t, "42P01", byType["42P01"]["db.response.status_code"].AsString())

	require.Contains(t, byType, "_OTHER", "another error is recorded as _OTHER")
	assert.Equal(t, "PREPARE", byType["_OTHER"]["db.operation.name"].AsString())
	assert.NotContains(t, byType["_OTHER"], attribute.Key("db.response.status_code"))
}

func TestNoRowsIsNotAnError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	_, tr := setupTestTracer(t)
	reader := setupMetrics(t)

	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{Err: pgx.ErrNoRows})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	assert.NotContains(t, pointAttrs(points[0]), attribute.Key("error.type"))
}

func TestBatchWithFailedQueryRecordsError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	_, tr := setupTestTracer(t)
	reader := setupMetrics(t)

	// A query of the batch fails, but the batch itself ends without an error.
	ctx := tr.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1"})
	tr.TraceBatchQuery(
		ctx,
		nil,
		pgx.TraceBatchQueryData{SQL: "INSERT INTO items VALUES (1)", Err: &pgconn.PgError{Code: "23505"}},
	)
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 2", Err: pgx.ErrNoRows})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	assert.Equal(t, "BATCH", a["db.operation.name"].AsString())
	assert.Equal(t, "23505", a["error.type"].AsString())
	assert.Equal(t, "23505", a["db.response.status_code"].AsString())
}

func TestBatchWithFailedQueriesRecordsLastError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)
	reader := setupMetrics(t)

	// Two queries of the batch fail with distinct errors.
	ctx := tr.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{})
	tr.TraceBatchQuery(
		ctx,
		nil,
		pgx.TraceBatchQueryData{SQL: "INSERT INTO items VALUES (1)", Err: &pgconn.PgError{Code: "23505"}},
	)
	tr.TraceBatchQuery(
		ctx,
		nil,
		pgx.TraceBatchQueryData{SQL: "SELECT * FROM missing", Err: &pgconn.PgError{Code: "42P01"}},
	)
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

	points := durationPoints(t, reader)
	require.Len(t, points, 1)
	a := pointAttrs(points[0])
	assert.Equal(t, "42P01", a["error.type"].AsString(), "the metric carries the last error")
	assert.Equal(t, "42P01", a["db.response.status_code"].AsString())

	spans := sr.Ended()
	require.Len(t, spans, 1)
	spanAttrs := map[attribute.Key]attribute.Value{}
	for _, kv := range spans[0].Attributes() {
		spanAttrs[kv.Key] = kv.Value
	}
	assert.Equal(t, a["error.type"], spanAttrs["error.type"], "the metric and the span agree on error.type")
	assert.Equal(t, a["db.response.status_code"], spanAttrs["db.response.status_code"])
}

// The SDK's span recorder only observes recording spans. Track calls to End
// directly so the test can also verify the lifecycle of dropped spans.
type endTrackingSpan struct {
	trace.Span
	ends int
}

func (s *endTrackingSpan) End(options ...trace.SpanEndOption) {
	s.ends++
	s.Span.End(options...)
}

func trackSpanEnd(ctx context.Context, t *testing.T, key any) *endTrackingSpan {
	t.Helper()
	c, ok := ctx.Value(key).(*call)
	require.True(t, ok)
	require.NotNil(t, c)
	require.True(t, c.span.SpanContext().IsValid())
	require.False(t, c.span.IsRecording())
	tracked := &endTrackingSpan{Span: c.span}
	c.span = tracked
	return tracked
}

func TestDurationRecordedWhenNotSampled(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.NeverSample()),
		sdktrace.WithSpanProcessor(sr),
	)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tr := &tracer{tr: tp.Tracer(instrumentationName)}
	reader := setupMetrics(t)

	ctx := tr.TraceQueryStart(context.Background(), nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	querySpan := trackSpanEnd(ctx, t, queryCallKey{})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})
	assert.Equal(t, 1, querySpan.ends, "TraceQueryEnd must end the non-recording span")

	ctx = tr.TraceBatchStart(context.Background(), nil, pgx.TraceBatchStartData{})
	batchSpan := trackSpanEnd(ctx, t, batchCallKey{})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1", Err: errors.New("boom")})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
	assert.Equal(t, 1, batchSpan.ends, "TraceBatchEnd must end the non-recording span")

	ctx = tr.TraceCopyFromStart(
		context.Background(),
		nil,
		pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}},
	)
	copySpan := trackSpanEnd(ctx, t, copyCallKey{})
	tr.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})
	assert.Equal(t, 1, copySpan.ends, "TraceCopyFromEnd must end the non-recording span")

	ctx = tr.TracePrepareStart(context.Background(), nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
	prepareSpan := trackSpanEnd(ctx, t, prepareCallKey{})
	tr.TracePrepareEnd(ctx, nil, pgx.TracePrepareEndData{})
	assert.Equal(t, 1, prepareSpan.ends, "TracePrepareEnd must end the non-recording span")

	assert.Empty(t, sr.Ended(), "no span is sampled")
	var total uint64
	var batch map[attribute.Key]attribute.Value
	for _, p := range durationPoints(t, reader) {
		total += p.Count
		if a := pointAttrs(p); a["db.operation.name"].AsString() == "BATCH" {
			batch = a
		}
	}
	assert.Equal(t, uint64(4), total, "every call is measured")
	require.NotNil(t, batch, "the batch is measured")
	assert.Equal(t, "_OTHER", batch["error.type"].AsString(), "a failed batch query is tracked without a sampled span")
}

func TestDisabledOrSuppressedRecordsNoDuration(t *testing.T) {
	run := func(tr *tracer, ctx context.Context) {
		qCtx := tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
		tr.TraceQueryEnd(qCtx, nil, pgx.TraceQueryEndData{})
		bCtx := tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{})
		tr.TraceBatchQuery(bCtx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1"})
		tr.TraceBatchEnd(bCtx, nil, pgx.TraceBatchEndData{})
		cCtx := tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}})
		tr.TraceCopyFromEnd(cCtx, nil, pgx.TraceCopyFromEndData{})
		pCtx := tr.TracePrepareStart(ctx, nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
		tr.TracePrepareEnd(pCtx, nil, pgx.TracePrepareEndData{})
	}

	t.Run("disabled", func(t *testing.T) {
		t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "pgx")
		_, tr := setupTestTracer(t)
		reader := setupMetrics(t)

		run(tr, context.Background())

		assert.Empty(t, durationPoints(t, reader))
	})

	t.Run("called through database/sql", func(t *testing.T) {
		t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
		_, tr := setupTestTracer(t)
		reader := setupMetrics(t)

		// database/sql measures these calls itself.
		run(tr, runtime.SuppressSQLDriverInstrumentation(context.Background()))

		assert.Empty(t, durationPoints(t, reader))
	})
}
