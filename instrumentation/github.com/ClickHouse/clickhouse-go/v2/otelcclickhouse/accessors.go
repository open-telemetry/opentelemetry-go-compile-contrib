//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package clickhouse

import (
	"context"
	_ "unsafe"
)

// This file is added to package clickhouse at compile time. The hooks receive
// the unexported *clickhouse, *batch, *httpBatch and *rows receivers as `any`
// and cannot read their fields, so it hands the hook package three accessors.

//go:linkname otelcSetAccessors go.opentelemetry.io/otelc-contrib/instrumentation/github.com/ClickHouse/clickhouse-go/v2/otelcclickhouse.setAccessors
func otelcSetAccessors(
	options func(any) *Options,
	batchContext func(any) context.Context,
	rowsRead func(any) *any,
)

func init() {
	otelcSetAccessors(
		func(conn any) *Options {
			if c, ok := conn.(*clickhouse); ok && c != nil {
				return c.opt
			}
			return nil
		},
		func(b any) context.Context {
			switch b := b.(type) {
			case *batch:
				if b != nil {
					return b.ctx
				}
			case *httpBatch:
				if b != nil {
					return b.ctx
				}
			}
			return nil
		},
		// OtelcRead is the field otelc.yaml adds to rows.
		func(r any) *any {
			if r, ok := r.(*rows); ok && r != nil {
				return &r.OtelcRead
			}
			return nil
		},
	)
}
