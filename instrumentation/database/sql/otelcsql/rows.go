// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package db

import (
	"database/sql"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/rowsspan"
	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/semconv"
)

// These hooks give the rows of a traced query a rows span, see package
// rowsspan. The read state lives in the OtelcRead field added to sql.Rows, so
// counting a row costs a type assertion and an atomic add, and the state goes
// away with the rows.

// startRowsRead attaches a read to rows returned by a traced query. It runs in
// the after hook of each QueryContext, once the query span has ended, so the
// read starts where the query span ends.
func startRowsRead(ictx hook.HookContext, rows *sql.Rows, err error) {
	if rows == nil || err != nil {
		return
	}
	st, ok := ictx.GetData().(*queryState)
	if !ok || st.span == nil || !st.span.SpanContext().IsSampled() {
		return
	}
	rows.OtelcRead = rowsspan.Start(st.ctx, tracer, "rows "+semconv.SpanName(st.req))
}

// beforeRowsNextInstrumentation passes rows from a traced query to
// afterRowsNextInstrumentation.
func beforeRowsNextInstrumentation(ictx hook.HookContext, rows *sql.Rows) {
	if rows == nil {
		return
	}
	if r, ok := rows.OtelcRead.(*rowsspan.Read); ok {
		r.Next()
		ictx.SetData(rows)
	}
}

// afterRowsNextInstrumentation counts a row each time Next returns true. When
// Next returns false with an error, it ends the read: a canceled context
// closes the rows through the private close, so Close never runs, and a
// deferred Close would end the span late. Without an error, false is the end
// of a result set, and Close ends the read after the last one.
func afterRowsNextInstrumentation(ictx hook.HookContext, ok bool) {
	rows, traced := ictx.GetData().(*sql.Rows)
	if !traced {
		return
	}
	r := rows.OtelcRead.(*rowsspan.Read)
	if ok {
		r.Row()
	} else if err := rows.Err(); err != nil {
		r.End(err)
	}
}

// beforeRowsCloseInstrumentation passes rows from a traced query to
// afterRowsCloseInstrumentation. Next calls Close when it reaches the end of
// the result, so this also runs when the caller never calls Close.
func beforeRowsCloseInstrumentation(ictx hook.HookContext, rows *sql.Rows) {
	if rows == nil {
		return
	}
	if _, ok := rows.OtelcRead.(*rowsspan.Read); ok {
		ictx.SetData(rows)
	}
}

// afterRowsCloseInstrumentation ends the read. Its error is the one Rows.Err
// reports, such as a failure while fetching the result or a canceled context,
// or else the error Close returned.
func afterRowsCloseInstrumentation(ictx hook.HookContext, err error) {
	rows, ok := ictx.GetData().(*sql.Rows)
	if !ok || rows == nil {
		return
	}
	r, ok := rows.OtelcRead.(*rowsspan.Read)
	if !ok {
		return
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		err = rowsErr
	}
	r.End(err)
}
