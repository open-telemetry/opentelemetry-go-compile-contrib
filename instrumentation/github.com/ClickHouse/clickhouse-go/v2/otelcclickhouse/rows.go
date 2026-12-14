// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"
)

// The Query span ends when the first block of the result arrives. Reading the
// rows streams the rest of the result from the server while the caller scans
// it, and can take far longer than the Query call. A rows span covers that
// time: it starts when Query returns, ends when the rows are closed (by Close,
// or by Next at the end of the result), is a child of the Query span, and
// carries db.response.returned_rows, the number of times Next returned true.
// Rows closed without a call to Next get no span.
//
// The read state lives in a field that otelc.yaml adds to *rows, so counting
// a row costs an accessor call, a type assertion and an atomic add, and the
// state goes away with the rows. Only rows of a traced Query have one: Select,
// QueryRow and database/sql read their rows inside a span of their own.

// rowsRead is the state of reading the rows of one traced Query. Its fields
// are atomic so that a Close racing a Next is not a data race.
type rowsRead struct {
	// ctx holds the Query span, the parent of the rows span.
	ctx   context.Context
	name  string
	start time.Time
	// rows is the number of times Next returned true.
	rows atomic.Int64
	// read records that Next was called at least once.
	read atomic.Bool
	// done records that end ran.
	done atomic.Bool
}

// startRowsRead attaches a read to the rows a traced Query returned.
func startRowsRead(ctx context.Context, rows driver.Rows, name string) {
	if field := accessors.rowsRead(rows); field != nil {
		*field = &rowsRead{ctx: ctx, name: name, start: time.Now()}
	}
}

// readOf returns the read of rows, or nil if they are not from a traced Query.
func readOf(rows any) *rowsRead {
	field := accessors.rowsRead(rows)
	if field == nil {
		return nil
	}
	r, _ := (*field).(*rowsRead)
	return r
}

// BeforeRowsNext passes the read of rows to AfterRowsNext. It marks the rows
// as read here rather than in AfterRowsNext, because Next closes the rows
// before it returns false at the end of the result.
func BeforeRowsNext(ictx hook.HookContext, rows any) {
	r := readOf(rows)
	if r == nil {
		return
	}
	if !r.read.Load() {
		r.read.Store(true)
	}
	ictx.SetData(r)
}

// AfterRowsNext counts a row each time Next returns true.
func AfterRowsNext(ictx hook.HookContext, ok bool) {
	if !ok {
		return
	}
	if r, traced := ictx.GetData().(*rowsRead); traced {
		r.rows.Add(1)
	}
}

// BeforeRowsClose passes rows from a traced Query to AfterRowsClose.
func BeforeRowsClose(ictx hook.HookContext, rows any) {
	if readOf(rows) != nil {
		ictx.SetData(rows)
	}
}

// AfterRowsClose ends the read. Its error is the one the rows report, such as
// a server exception in a later block, or else the error Close returned.
func AfterRowsClose(ictx hook.HookContext, err error) {
	rows := ictx.GetData()
	r := readOf(rows)
	if r == nil {
		return
	}
	if er, ok := rows.(interface{ Err() error }); ok {
		if rowsErr := er.Err(); rowsErr != nil {
			err = rowsErr
		}
	}
	r.end(err)
}

// end records the rows span, once, if Next was called.
func (r *rowsRead) end(err error) {
	if !r.done.CompareAndSwap(false, true) || !r.read.Load() {
		return
	}
	_, span := tracer().Start(r.ctx, r.name,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithTimestamp(r.start),
		trace.WithAttributes(semconv.DBResponseReturnedRows(int(r.rows.Load()))),
	)
	if err != nil {
		recordError(span, err)
	}
	span.End()
}
