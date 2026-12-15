// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package rowsspan

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func setup(t *testing.T) (*tracetest.SpanRecorder, trace.Tracer) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return sr, tp.Tracer("test")
}

func attrs(s sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	m := map[attribute.Key]attribute.Value{}
	for _, kv := range s.Attributes() {
		m[kv.Key] = kv.Value
	}
	return m
}

// read drives r the way the hooks do for a result of n rows read to its end.
func read(r *Read, n int) {
	for range n {
		r.Next()
		r.Row()
	}
	r.Next()
}

func TestAttempted(t *testing.T) {
	r := &Read{}
	assert.False(t, r.Attempted())
	r.Next()
	assert.True(t, r.Attempted())
}

func TestReadToEnd(t *testing.T) {
	sr, tracer := setup(t)
	ctx, query := tracer.Start(context.Background(), "SELECT testdb")
	query.End()

	r := Start(ctx, tracer, "rows SELECT testdb")
	time.Sleep(time.Millisecond)
	read(r, 116)
	r.End(nil)
	r.End(nil) // the caller's Close after Next closed the rows

	spans := sr.Ended()
	require.Len(t, spans, 2)
	s := spans[1]
	assert.Equal(t, "rows SELECT testdb", s.Name())
	assert.Equal(t, trace.SpanKindInternal, s.SpanKind())
	assert.Equal(t, query.SpanContext().SpanID(), s.Parent().SpanID(), "child of the query span")
	assert.Equal(t, query.SpanContext().TraceID(), s.SpanContext().TraceID())
	assert.False(t, s.StartTime().Before(spans[0].EndTime()), "starts when the query returns")
	assert.GreaterOrEqual(t, s.EndTime().Sub(s.StartTime()), time.Millisecond)
	assert.Equal(t, int64(116), attrs(s)["db.response.returned_rows"].AsInt64())
	assert.Equal(t, codes.Unset, s.Status().Code)
	_, hasErr := attrs(s)["error.type"]
	assert.False(t, hasErr)
}

func TestEmptyResult(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	read(r, 0)
	r.End(nil)

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, int64(0), attrs(sr.Ended()[0])["db.response.returned_rows"].AsInt64())
}

func TestClosedEarly(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	r.Next()
	r.Row()
	r.Next()
	r.Row()
	r.End(nil)

	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, int64(2), attrs(sr.Ended()[0])["db.response.returned_rows"].AsInt64())
}

func TestClosedUnread(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	r.End(nil)
	// A Next after Close does not bring the span back.
	r.Next()
	r.End(nil)

	assert.Empty(t, sr.Ended())
}

func TestReadError(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	r.Next()
	r.Row()
	r.Next()
	r.End(context.Canceled)

	require.Len(t, sr.Ended(), 1)
	s := sr.Ended()[0]
	assert.Equal(t, codes.Error, s.Status().Code)
	assert.Equal(t, context.Canceled.Error(), s.Status().Description)
	a := attrs(s)
	assert.Equal(t, int64(1), a["db.response.returned_rows"].AsInt64())
	assert.Equal(t, "*errors.errorString", a["error.type"].AsString())
	require.Len(t, s.Events(), 1)
	assert.Equal(t, "exception", s.Events()[0].Name)
}

type driverError struct{}

func (driverError) Error() string { return "bad connection" }

func TestReadErrorType(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	r.Next()
	r.End(fmt.Errorf("reading rows: %w", driverError{}))

	require.Len(t, sr.Ended(), 1)
	// The type of the error itself, as semconv.ErrorType names it.
	assert.Equal(t, "*fmt.wrapError", attrs(sr.Ended()[0])["error.type"].AsString())

	r = Start(context.Background(), tracer, "rows SELECT")
	r.Next()
	r.End(driverError{})

	require.Len(t, sr.Ended(), 2)
	assert.Equal(t,
		"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/rowsspan.driverError",
		attrs(sr.Ended()[1])["error.type"].AsString())
}

func TestConcurrentCloseAndNext(t *testing.T) {
	sr, tracer := setup(t)

	r := Start(context.Background(), tracer, "rows SELECT")
	done := make(chan struct{})
	go func() {
		defer close(done)
		read(r, 1000)
	}()
	r.Next()
	r.End(nil)
	<-done
	r.End(nil)

	assert.Len(t, sr.Ended(), 1)
}

func TestNoAllocationPerRow(t *testing.T) {
	_, tracer := setup(t)
	r := Start(context.Background(), tracer, "rows SELECT")

	allocs := testing.AllocsPerRun(1000, func() {
		r.Next()
		r.Row()
	})
	assert.Zero(t, allocs)
}
