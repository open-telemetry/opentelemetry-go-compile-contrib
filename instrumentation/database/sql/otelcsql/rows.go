// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package db

import (
	"database/sql"
	_ "unsafe"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/rowsspan"
	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/semconv"
)

// The query after-hook runs after Rows.initContextClose may have started the
// cancellation goroutine. Attach under the same lock that protects close.
//
//go:linkname attachRowsRead database/sql.otelcAttachRowsRead
func attachRowsRead(rows *sql.Rows, read any)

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
	attachRowsRead(rows, rowsspan.Start(st.ctx, tracer, "rows "+semconv.SpanName(st.req)))
}
