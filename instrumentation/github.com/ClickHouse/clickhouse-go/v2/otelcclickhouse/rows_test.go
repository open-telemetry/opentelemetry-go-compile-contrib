// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// fakeRows stands in for the driver's *rows; read is the field otelc.yaml
// adds to it.
type fakeRows struct {
	driver.Rows
	read any
	err  error
}

func (r *fakeRows) Err() error { return r.err }

// query runs the Query hooks and returns the rows the caller gets.
func query(ctx context.Context, t *testing.T, q string) *fakeRows {
	t.Helper()
	rows := &fakeRows{}
	ictx := newMockHookContext()
	BeforeQuery(ictx, newConn(), ctx, q)
	AfterQuery(ictx, rows, nil)
	return rows
}

// next runs (*rows).Next with its hooks; more is what Next returns. Like the
// driver, Next closes the rows before it returns false.
func next(rows *fakeRows, more bool) {
	ictx := newMockHookContext()
	BeforeRowsNext(ictx, rows)
	if !more {
		closeRows(rows)
	}
	AfterRowsNext(ictx, more)
}

func closeRows(rows *fakeRows) {
	ictx := newMockHookContext()
	BeforeRowsClose(ictx, rows)
	AfterRowsClose(ictx, rows.err)
}

func TestRowsReadToEnd(t *testing.T) {
	sr := setup(t)
	ctx, parent := parentContext(t)

	rows := query(ctx, t, "SELECT id FROM events")
	time.Sleep(time.Millisecond)
	for range 116 {
		next(rows, true)
	}
	next(rows, false)
	closeRows(rows) // the caller's deferred Close

	spans := sr.Ended()
	require.Len(t, spans, 2)
	q, r := spans[0], spans[1]
	assert.Equal(t, "SELECT analytics", q.Name())
	assert.Equal(t, parent.SpanID(), q.Parent().SpanID())
	assert.Equal(t, "rows SELECT analytics", r.Name())
	assert.Equal(t, trace.SpanKindInternal, r.SpanKind())
	assert.Equal(t, q.SpanContext().SpanID(), r.Parent().SpanID(), "child of the Query span")
	assert.False(t, r.StartTime().Before(q.EndTime()), "starts when Query returns")
	assert.GreaterOrEqual(t, r.EndTime().Sub(r.StartTime()), time.Millisecond)
	assert.Equal(t, int64(116), attrs(r)["db.response.returned_rows"].AsInt64())
	assert.Equal(t, codes.Unset, r.Status().Code)
}

func TestRowsClosedEarly(t *testing.T) {
	sr := setup(t)

	rows := query(context.Background(), t, "SELECT id FROM events")
	next(rows, true)
	next(rows, true)
	closeRows(rows)

	spans := sr.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, int64(2), attrs(spans[1])["db.response.returned_rows"].AsInt64())
}

func TestRowsNotRead(t *testing.T) {
	sr := setup(t)

	rows := query(context.Background(), t, "SELECT id FROM events")
	closeRows(rows)

	require.Len(t, sr.Ended(), 1, "only the Query span")
}

func TestRowsServerException(t *testing.T) {
	sr := setup(t)

	rows := query(context.Background(), t, "SELECT throwIf(number = 3) FROM numbers(10)")
	next(rows, true)
	rows.err = &ch.Exception{Code: 395, Message: "Value passed to 'throwIf' function is non-zero"}
	next(rows, false)

	spans := sr.Ended()
	require.Len(t, spans, 2)
	assert.Equal(t, codes.Unset, spans[0].Status().Code, "the Query span ended before the exception")
	r := spans[1]
	assert.Equal(t, codes.Error, r.Status().Code)
	a := attrs(r)
	assert.Equal(t, int64(1), a["db.response.returned_rows"].AsInt64())
	assert.Equal(t, "395", a["error.type"].AsString())
	assert.Equal(t, "395", a["db.response.status_code"].AsString())
}

func TestRowsOfUntracedQuery(t *testing.T) {
	sr := setup(t)

	// Rows from Select, QueryRow or database/sql carry no read.
	rows := &fakeRows{}
	next(rows, true)
	next(rows, false)
	// Values that are not rows are ignored.
	BeforeRowsNext(newMockHookContext(), struct{}{})
	BeforeRowsClose(newMockHookContext(), nil)

	assert.Empty(t, sr.Ended())
}

func TestRowsInsideSelect(t *testing.T) {
	sr := setup(t)
	conn := newConn()

	sel := newMockHookContext()
	BeforeSelect(sel, conn, context.Background(), &[]string{}, "SELECT name FROM users")
	selectCtx, ok := sel.GetParam(ctxParamIndex).(context.Context)
	require.True(t, ok)
	rows := &fakeRows{}
	q := newMockHookContext()
	BeforeQuery(q, conn, selectCtx, "SELECT name FROM users")
	AfterQuery(q, rows, nil)
	next(rows, true)
	next(rows, false)
	AfterSelect(sel, nil)

	spans := sr.Ended()
	require.Len(t, spans, 1, "only the Select span")
	assert.Equal(t, "SELECT analytics", spans[0].Name())
}

func TestRowsWithoutAccessors(t *testing.T) {
	// Before accessors.go installs its accessors, no rows have a read.
	ictx := newMockHookContext()
	BeforeRowsNext(ictx, &fakeRows{})
	AfterRowsNext(ictx, true)
	BeforeRowsClose(ictx, &fakeRows{})

	assert.Nil(t, ictx.GetData())
}

func TestRowsDisabled(t *testing.T) {
	sr := setup(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "clickhouse")

	rows := query(context.Background(), t, "SELECT id FROM events")
	next(rows, true)
	next(rows, false)

	assert.Empty(t, sr.Ended())
	assert.Nil(t, rows.read)
}

func TestRowsNoAllocationPerRow(t *testing.T) {
	setup(t)
	rows := query(context.Background(), t, "SELECT id FROM events")
	ictx := newMockHookContext()

	allocs := testing.AllocsPerRun(1000, func() {
		BeforeRowsNext(ictx, rows)
		AfterRowsNext(ictx, true)
	})
	assert.Zero(t, allocs)
}
