// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package clickhouse traces the native API of
// github.com/ClickHouse/clickhouse-go/v2.
//
// A driver.Conn returned by clickhouse.Open does not go through
// database/sql. Each call on it (Query, QueryRow, Select, Exec, AsyncInsert,
// Ping, PrepareBatch) and each Send of a batch it prepared gets one CLIENT
// span, whose parent is the span in the call's context. Reading the rows a
// Query returned gets a rows span too, see rows.go. Each of these calls also
// records db.client.operation.duration, see metrics.go.
package clickhouse

import (
	"context"
	"errors"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	chsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/ClickHouse/clickhouse-go/v2/otelcclickhouse/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/ClickHouse/clickhouse-go/v2/otelcclickhouse"
	instrumentationKey  = "clickhouse"

	// ctxParamIndex is the index of the context parameter of the hooked
	// *clickhouse methods; index 0 is the receiver.
	ctxParamIndex = 1
)

func enabled() bool { return runtime.Instrumented(instrumentationKey) }

// receiverAccessors read the unexported fields of the hooked receivers.
type receiverAccessors struct {
	options      func(conn any) *ch.Options
	batchContext func(batch any) context.Context
	// rowsRead returns the address of the OtelcRead field that otelc.yaml
	// adds to *rows, or nil for any other value.
	rowsRead func(rows any) *any
}

// accessors is set once, at init, by accessors.go, which is added to package
// clickhouse at compile time. Until then it reads nothing.
//
//nolint:gochecknoglobals // set through go:linkname, see setAccessors
var accessors = receiverAccessors{
	options:      func(any) *ch.Options { return nil },
	batchContext: func(any) context.Context { return nil },
	rowsRead:     func(any) *any { return nil },
}

// setAccessors is called through go:linkname by accessors.go.
func setAccessors(
	options func(any) *ch.Options,
	batchContext func(any) context.Context,
	rowsRead func(any) *any,
) {
	if options != nil {
		accessors.options = options
	}
	if batchContext != nil {
		accessors.batchContext = batchContext
	}
	if rowsRead != nil {
		accessors.rowsRead = rowsRead
	}
}

func tracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer(instrumentationName,
		trace.WithInstrumentationVersion(runtime.ModuleVersion()))
}

// inSelectKey marks the context Select passes to the Query it calls, so that
// Query is not traced inside the Select span.
type inSelectKey struct{}

// batchKey carries, in the context of a batch prepared on a native conn, what
// its Send span needs. Only marked batches are traced at Send, so batches
// prepared through database/sql (clickhouse.OpenDB) are not traced twice.
type batchKey struct{}

type batchInfo struct {
	server chsemconv.Server
	query  string
}

// BeforeQuery runs before (*clickhouse).Query.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeQuery(ictx hook.HookContext, conn any, ctx context.Context, query string, _ ...any) {
	if ctx != nil && ctx.Value(inSelectKey{}) != nil {
		return
	}
	if !enabled() {
		return
	}
	server := serverOf(conn)
	op := chsemconv.OperationName(query)
	spanCtx, span := startSpan(ctx, op, query, server)
	ictx.SetData(&queryCall{
		ctx:       spanCtx,
		span:      span,
		name:      chsemconv.SpanName(op, server.Namespace),
		timedCall: newTimedCall(op, server),
	})
}

// queryCall is what BeforeQuery hands to AfterQuery.
type queryCall struct {
	// ctx holds span.
	ctx  context.Context
	span trace.Span
	name string
	timedCall
}

// AfterQuery ends the Query span and records the duration of the call. Both
// end when Query returns, before the caller reads the rows; reading them gets
// a rows span, see rows.go.
func AfterQuery(ictx hook.HookContext, rows driver.Rows, err error) {
	q, ok := ictx.GetData().(*queryCall)
	if !ok || q == nil || q.span == nil {
		return
	}
	q.record(q.ctx, err)
	endSpan(q.span, err)
	if err == nil && rows != nil && q.span.SpanContext().IsSampled() {
		startRowsRead(q.ctx, rows, "rows "+q.name)
	}
}

// BeforeQueryRow runs before (*clickhouse).QueryRow.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeQueryRow(ictx hook.HookContext, conn any, ctx context.Context, query string, _ ...any) {
	start(ctx, ictx, conn, query)
}

// AfterQueryRow ends the QueryRow span with the row's error and records the
// duration of the call.
func AfterQueryRow(ictx hook.HookContext, row driver.Row) {
	var err error
	if row != nil {
		err = row.Err()
	}
	finish(ictx, err)
}

// BeforeSelect runs before (*clickhouse).Select. It passes the Select span
// and a marker in the context, so the Query that Select calls is neither
// traced nor timed.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeSelect(ictx hook.HookContext, conn any, ctx context.Context, _ any, query string, _ ...any) {
	if !enabled() {
		return
	}
	op := chsemconv.OperationName(query)
	server := serverOf(conn)
	ctx, span := startSpan(ctx, op, query, server)
	ictx.SetData(&selectCall{ctx: ctx, span: span, timedCall: newTimedCall(op, server)})
	ictx.SetParam(ctxParamIndex, context.WithValue(ctx, inSelectKey{}, true))
}

// selectCall is what BeforeSelect hands to AfterSelect.
type selectCall struct {
	// ctx holds span.
	ctx  context.Context
	span trace.Span
	timedCall
}

// AfterSelect ends the Select span and records the duration of the call,
// which includes reading the rows into the destination.
func AfterSelect(ictx hook.HookContext, err error) {
	s, ok := ictx.GetData().(*selectCall)
	if !ok || s == nil || s.span == nil {
		return
	}
	s.record(s.ctx, err)
	endSpan(s.span, err)
}

// BeforeExec runs before (*clickhouse).Exec.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeExec(ictx hook.HookContext, conn any, ctx context.Context, query string, _ ...any) {
	start(ctx, ictx, conn, query)
}

// AfterExec ends the Exec span and records the duration of the call.
func AfterExec(ictx hook.HookContext, err error) { finish(ictx, err) }

// BeforeAsyncInsert runs before (*clickhouse).AsyncInsert.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforeAsyncInsert(ictx hook.HookContext, conn any, ctx context.Context, query string, _ bool, _ ...any) {
	start(ctx, ictx, conn, query)
}

// AfterAsyncInsert ends the AsyncInsert span and records the duration of the
// call.
func AfterAsyncInsert(ictx hook.HookContext, err error) { finish(ictx, err) }

// BeforePing runs before (*clickhouse).Ping.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforePing(ictx hook.HookContext, conn any, ctx context.Context) {
	if !enabled() {
		return
	}
	startCall(ctx, ictx, "PING", "", serverOf(conn))
}

// AfterPing ends the Ping span and records the duration of the call.
func AfterPing(ictx hook.HookContext, err error) { finish(ictx, err) }

// BeforePrepareBatch runs before (*clickhouse).PrepareBatch. Besides the
// span of the call, it marks the context the batch keeps, so that the
// batch's Send is traced too. The marked context is the caller's, so the
// Send span is a sibling of the PrepareBatch span, not its child.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func BeforePrepareBatch(
	ictx hook.HookContext,
	conn any,
	ctx context.Context,
	query string,
	_ ...driver.PrepareBatchOption,
) {
	// clickhouse-go cannot run with a nil context; there is nothing to trace.
	if !enabled() || ctx == nil {
		return
	}
	server := serverOf(conn)
	startCall(ctx, ictx, chsemconv.OperationName(query), query, server)
	info := &batchInfo{server: server, query: query}
	ictx.SetParam(ctxParamIndex, context.WithValue(ctx, batchKey{}, info))
}

// AfterPrepareBatch ends the PrepareBatch span and records the duration of
// the call.
func AfterPrepareBatch(ictx hook.HookContext, _ driver.Batch, err error) { finish(ictx, err) }

// BeforeBatchSend runs before (*batch).Send and (*httpBatch).Send. It traces
// only batches prepared on a native conn: one span for the whole batch,
// whatever the number of rows appended to it.
func BeforeBatchSend(ictx hook.HookContext, b any) {
	ctx := accessors.batchContext(b)
	if ctx == nil {
		return
	}
	info, ok := ctx.Value(batchKey{}).(*batchInfo)
	if !ok || !enabled() {
		return
	}
	startCall(ctx, ictx, chsemconv.OperationName(info.query), info.query, info.server)
}

// AfterBatchSend ends the Send span and records the duration of the call.
func AfterBatchSend(ictx hook.HookContext, err error) { finish(ictx, err) }

func start(ctx context.Context, ictx hook.HookContext, conn any, query string) {
	if !enabled() {
		return
	}
	startCall(ctx, ictx, chsemconv.OperationName(query), query, serverOf(conn))
}

// call is what the Before hook of a call hands to its After hook, see finish.
type call struct {
	// ctx holds span.
	ctx  context.Context
	span trace.Span
	timedCall
}

// startCall starts the span of a call and the measurement of its duration,
// and stores both for the After hook of the call.
func startCall(ctx context.Context, ictx hook.HookContext, op, query string, server chsemconv.Server) {
	spanCtx, span := startSpan(ctx, op, query, server)
	ictx.SetData(&call{ctx: spanCtx, span: span, timedCall: newTimedCall(op, server)})
}

// startSpan starts the CLIENT span of a call. The After hook of the same call
// ends it, see finish.
func startSpan(ctx context.Context, op, query string, server chsemconv.Server) (context.Context, trace.Span) {
	if ctx == nil {
		ctx = context.Background()
	}
	//nolint:spancheck // ended by the After hook of the call, see finish
	return tracer().Start(ctx, chsemconv.SpanName(op, server.Namespace),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(chsemconv.ClientTraceAttrs(chsemconv.Request{
			Operation: op,
			Query:     query,
			Server:    server,
		})...))
}

func serverOf(conn any) chsemconv.Server {
	opt := accessors.options(conn)
	if opt == nil {
		return chsemconv.Server{}
	}
	return chsemconv.ServerFromAddrs(opt.Addr, opt.Auth.Database)
}

// finish records the duration of a call started with startCall and ends its
// span.
func finish(ictx hook.HookContext, err error) {
	c, ok := ictx.GetData().(*call)
	if !ok || c == nil || c.span == nil {
		return
	}
	c.record(c.ctx, err)
	endSpan(c.span, err)
}

// endSpan ends span, recording err if it is not nil.
func endSpan(span trace.Span, err error) {
	if err != nil {
		recordError(span, err)
	}
	span.End()
}

// recordError records err on span, with the code of a server exception.
func recordError(span trace.Span, err error) {
	span.SetAttributes(chsemconv.ErrorAttrs(exceptionCode(err))...)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// exceptionCode returns the code of the ClickHouse server exception in err,
// or 0 when err did not come from the server.
func exceptionCode(err error) int32 {
	if exc, isExc := errors.AsType[*ch.Exception](err); isExc {
		return exc.Code
	}
	return 0
}
