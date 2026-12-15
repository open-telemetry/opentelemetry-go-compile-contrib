// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package rowsspan records the time a caller spends reading the rows of a
// query.
//
// The client span of a query ends when the query call returns, before the
// caller reads the rows. Reading them can take far longer than the query: the
// driver fetches the rest of the result from the server while the caller
// scans it. A rows span covers that time. It starts when the query call
// returns and ends when the rows are closed, is a child of the query span, and
// carries db.response.returned_rows. Rows closed before they were read get no
// span.
package rowsspan

import (
	"context"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// Read is the state of reading the rows of one traced query. Its methods are
// safe for concurrent use, so that a Close racing a Next is not a data race.
type Read struct {
	// ctx holds the query span, the parent of the rows span.
	ctx    context.Context
	tracer trace.Tracer
	name   string
	start  time.Time
	// rows is the number of rows read.
	rows atomic.Int64
	// read records that the caller asked for a row at least once.
	read atomic.Bool
	// done records that End ran.
	done atomic.Bool
}

// Start begins a read when the query call that returned the rows returns.
// ctx must hold the query span. name is the name of the rows span.
func Start(ctx context.Context, tracer trace.Tracer, name string) *Read {
	return &Read{ctx: ctx, tracer: tracer, name: name, start: time.Now()}
}

// Next records that the caller asked for a row. It runs before the driver
// looks for the row, because the driver may close the rows, and so call End,
// before it reports the end of the result.
func (r *Read) Next() {
	if !r.read.Load() {
		r.read.Store(true)
	}
}

// Attempted reports whether the caller has asked for a row.
func (r *Read) Attempted() bool { return r.read.Load() }

// Row counts a row the caller read.
func (r *Read) Row() { r.rows.Add(1) }

// End records the rows span, once, if the caller asked for a row. err is the
// error that ended the read, if any.
func (r *Read) End(err error) {
	if !r.done.CompareAndSwap(false, true) || !r.read.Load() {
		return
	}
	_, span := r.tracer.Start(r.ctx, r.name,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithTimestamp(r.start),
		trace.WithAttributes(semconv.DBResponseReturnedRows(int(r.rows.Load()))),
	)
	if err != nil {
		span.SetAttributes(semconv.ErrorType(err))
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}
