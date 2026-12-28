// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pgx

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/jackc/pgx/v5/otelcpgx"
	instrumentationKey  = "pgx"
	expectedConnAttrs   = 5
)

type tracer struct {
	tr trace.Tracer
}

func newTracer() *tracer {
	return &tracer{
		tr: otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(runtime.ModuleVersion()),
		),
	}
}

func skipLeadingComments(query string) string {
	s := strings.TrimSpace(query)
	for {
		switch {
		case strings.HasPrefix(s, "--"):
			end := strings.IndexAny(s, "\r\n")
			if end < 0 {
				return ""
			}
			s = strings.TrimSpace(s[end+1:])
		case strings.HasPrefix(s, "/*"):
			depth := 1
			i := 2
			chars := []rune(s)
			n := len(chars)
			for i < n && depth > 0 {
				switch {
				case i+1 < n && chars[i] == '/' && chars[i+1] == '*':
					depth++
					i += 2
				case i+1 < n && chars[i] == '*' && chars[i+1] == '/':
					depth--
					i += 2
				default:
					i++
				}
			}
			if depth > 0 {
				return ""
			}
			s = strings.TrimSpace(string(chars[i:]))
		default:
			return s
		}
	}
}

// operationName returns the uppercased first SQL keyword (e.g. SELECT, INSERT, UPDATE).
// It stops the keyword at the first character that is not a letter.
func operationName(query string) string {
	trimmed := skipLeadingComments(query)
	if trimmed == "" {
		return ""
	}
	end := strings.IndexFunc(trimmed, func(r rune) bool {
		return !unicode.IsLetter(r)
	})
	if end == 0 {
		return ""
	}
	if end > 0 {
		trimmed = trimmed[:end]
	}
	return strings.ToUpper(trimmed)
}

// The context keys under which a Trace*Start hook stores the *call of the
// matching Trace*End hook.
type (
	queryCallKey   struct{}
	batchCallKey   struct{}
	copyCallKey    struct{}
	prepareCallKey struct{}
)

func formatSpanName(op, target string) string {
	switch {
	case op != "" && target != "":
		return op + " " + target
	case op != "":
		return op
	case target != "":
		return target
	default:
		return semconv.DBSystemNamePostgreSQL.Value.AsString()
	}
}

func connDatabase(conn *pgx.Conn) string {
	if conn != nil && conn.Config() != nil {
		return conn.Config().Database
	}
	return ""
}

func errorAttributes(err error) []attribute.KeyValue {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code != "" {
		return []attribute.KeyValue{
			semconv.ErrorTypeKey.String(pgErr.Code),
			semconv.DBResponseStatusCode(pgErr.Code),
		}
	}
	return []attribute.KeyValue{semconv.ErrorTypeOther}
}

func recordSpanError(span trace.Span, err error) {
	span.SetAttributes(errorAttributes(err)...)
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

func configAttributes(cfg *pgx.ConnConfig) []attribute.KeyValue {
	if cfg == nil {
		return []attribute.KeyValue{semconv.DBSystemNamePostgreSQL}
	}

	attrs := make([]attribute.KeyValue, 0, expectedConnAttrs)
	attrs = append(attrs, semconv.DBSystemNamePostgreSQL)

	if cfg.Database != "" {
		attrs = append(attrs, semconv.DBNamespace(cfg.Database))
	}

	isUnixSocket := false
	if cfg.Host != "" {
		host := cfg.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		network, _ := pgconn.NetworkAddress(host, cfg.Port)
		attrs = append(attrs, semconv.ServerAddress(host))
		if network == "unix" {
			isUnixSocket = true
			attrs = append(attrs, semconv.NetworkTransportUnix)
		} else {
			attrs = append(attrs, semconv.NetworkTransportTCP)
		}
	}
	if !isUnixSocket && cfg.Port > 0 {
		attrs = append(attrs, semconv.ServerPort(int(cfg.Port)))
	}

	return attrs
}

func connAttributes(conn *pgx.Conn) []attribute.KeyValue {
	if conn == nil {
		return []attribute.KeyValue{semconv.DBSystemNamePostgreSQL}
	}
	return configAttributes(conn.Config())
}

func (t *tracer) TraceQueryStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	if !isEnabled() || runtime.IsSQLDriverInstrumentationSuppressed(ctx) {
		return ctx
	}

	op := operationName(data.SQL)
	spanName := formatSpanName(op, connDatabase(conn))

	attrs := connAttributes(conn)
	if data.SQL != "" {
		attrs = append(attrs, semconv.DBQueryText(sanitizeSQL(data.SQL)))
	}
	if op != "" {
		attrs = append(attrs, semconv.DBOperationName(op))
	}

	//nolint:spancheck // span is ended in TraceQueryEnd
	ctx, span := t.tr.Start(
		ctx,
		spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	c := newCall(span, conn, op)
	return context.WithValue(ctx, queryCallKey{}, c) //nolint:spancheck // span is ended in TraceQueryEnd
}

func (*tracer) TraceQueryEnd(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceQueryEndData,
) {
	if !isEnabled() {
		return
	}

	c, ok := ctx.Value(queryCallKey{}).(*call)
	if !ok || c == nil {
		return
	}
	err := data.Err
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	c.record(ctx, err)
	if c.span.IsRecording() && err != nil {
		recordSpanError(c.span, err)
	}

	// The SDK instrumentation tracks non-recording spans in GLS too, so
	// every span must be ended to remove it from the active span chain.
	c.span.End()
}

func (t *tracer) TraceBatchStart(
	ctx context.Context,
	conn *pgx.Conn,
	_ pgx.TraceBatchStartData,
) context.Context {
	if !isEnabled() || runtime.IsSQLDriverInstrumentationSuppressed(ctx) {
		return ctx
	}

	spanName := formatSpanName("BATCH", connDatabase(conn))

	attrs := connAttributes(conn)
	attrs = append(attrs, semconv.DBOperationName("BATCH"))

	//nolint:spancheck // span is ended in TraceBatchEnd
	ctx, span := t.tr.Start(
		ctx,
		spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	c := newCall(span, conn, "BATCH")
	return context.WithValue(ctx, batchCallKey{}, c) //nolint:spancheck // span is ended in TraceBatchEnd
}

func (*tracer) TraceBatchQuery(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceBatchQueryData,
) {
	if !isEnabled() {
		return
	}

	c, ok := ctx.Value(batchCallKey{}).(*call)
	if !ok || c == nil {
		return
	}
	if data.Err == nil || errors.Is(data.Err, pgx.ErrNoRows) {
		return
	}
	// The last failed query sets the batch error, as it sets the span's
	// error attributes, and it is kept whether or not the span is sampled.
	c.err = data.Err
	if c.span.IsRecording() {
		recordSpanError(c.span, data.Err)
	}
}

func (*tracer) TraceBatchEnd(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceBatchEndData,
) {
	if !isEnabled() {
		return
	}

	c, ok := ctx.Value(batchCallKey{}).(*call)
	if !ok || c == nil {
		return
	}
	err := data.Err
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	// A batch whose query failed is measured as failed, like its span.
	measured := err
	if measured == nil {
		measured = c.err
	}
	c.record(ctx, measured)
	if c.span.IsRecording() && err != nil {
		recordSpanError(c.span, err)
	}

	c.span.End()
}

func (t *tracer) TraceCopyFromStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceCopyFromStartData,
) context.Context {
	if !isEnabled() || runtime.IsSQLDriverInstrumentationSuppressed(ctx) {
		return ctx
	}

	target := connDatabase(conn)
	if len(data.TableName) > 0 {
		target = data.TableName.Sanitize()
	}
	spanName := formatSpanName("COPY", target)

	attrs := connAttributes(conn)
	attrs = append(attrs, semconv.DBOperationName("COPY"))
	if len(data.TableName) > 0 {
		attrs = append(attrs, semconv.DBCollectionName(data.TableName.Sanitize()))
	}

	//nolint:spancheck // span is ended in TraceCopyFromEnd
	ctx, span := t.tr.Start(
		ctx,
		spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	c := newCall(span, conn, "COPY")
	return context.WithValue(ctx, copyCallKey{}, c) //nolint:spancheck // span is ended in TraceCopyFromEnd
}

func (*tracer) TraceCopyFromEnd(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TraceCopyFromEndData,
) {
	if !isEnabled() {
		return
	}

	c, ok := ctx.Value(copyCallKey{}).(*call)
	if !ok || c == nil {
		return
	}
	c.record(ctx, data.Err)
	if c.span.IsRecording() && data.Err != nil {
		recordSpanError(c.span, data.Err)
	}

	c.span.End()
}

func (t *tracer) TracePrepareStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TracePrepareStartData,
) context.Context {
	if !isEnabled() || runtime.IsSQLDriverInstrumentationSuppressed(ctx) {
		return ctx
	}

	spanName := formatSpanName("PREPARE", connDatabase(conn))

	attrs := connAttributes(conn)
	attrs = append(attrs, semconv.DBOperationName("PREPARE"))
	if data.SQL != "" {
		attrs = append(attrs, semconv.DBQueryText(sanitizeSQL(data.SQL)))
	}

	//nolint:spancheck // span is ended in TracePrepareEnd
	ctx, span := t.tr.Start(
		ctx,
		spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	c := newCall(span, conn, "PREPARE")
	return context.WithValue(ctx, prepareCallKey{}, c) //nolint:spancheck // span is ended in TracePrepareEnd
}

func (*tracer) TracePrepareEnd(
	ctx context.Context,
	_ *pgx.Conn,
	data pgx.TracePrepareEndData,
) {
	if !isEnabled() {
		return
	}

	c, ok := ctx.Value(prepareCallKey{}).(*call)
	if !ok || c == nil {
		return
	}
	c.record(ctx, data.Err)
	if c.span.IsRecording() && data.Err != nil {
		recordSpanError(c.span, data.Err)
	}

	c.span.End()
}

func (*tracer) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}

func (*tracer) TraceConnectEnd(_ context.Context, _ pgx.TraceConnectEndData) {
}

// chainedTracer chains multiple tracers so custom user tracers continue to fire.
type chainedTracer struct {
	tracers []pgx.QueryTracer
}

func hasTracer(t pgx.QueryTracer) bool {
	if _, ok := t.(*tracer); ok {
		return true
	}
	if ct, ok := t.(*chainedTracer); ok {
		return slices.ContainsFunc(ct.tracers, hasTracer)
	}
	return false
}

func chainTracer(existing, otelTracer pgx.QueryTracer) pgx.QueryTracer {
	if existing == nil {
		return otelTracer
	}
	if hasTracer(existing) {
		return existing
	}
	if ct, ok := existing.(*chainedTracer); ok {
		return &chainedTracer{tracers: append(ct.tracers, otelTracer)}
	}
	return &chainedTracer{tracers: []pgx.QueryTracer{existing, otelTracer}}
}

type (
	queryCtxKey   struct{}
	batchCtxKey   struct{}
	copyCtxKey    struct{}
	prepareCtxKey struct{}
	connectCtxKey struct{}
)

func (c *chainedTracer) TraceQueryStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceQueryStartData,
) context.Context {
	contexts := make([]context.Context, len(c.tracers))
	for i, tr := range c.tracers {
		//nolint:fatcontext // nested context chaining across tracers is intentional
		ctx = tr.TraceQueryStart(ctx, conn, data)
		contexts[i] = ctx
	}
	return context.WithValue(ctx, queryCtxKey{}, contexts)
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TraceQueryEnd(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceQueryEndData,
) {
	contexts, _ := ctx.Value(queryCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		tracerCtx := ctx
		if i < len(contexts) && contexts[i] != nil {
			tracerCtx = contexts[i]
		}
		tr.TraceQueryEnd(tracerCtx, conn, data)
	}
}

func (c *chainedTracer) TraceBatchStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceBatchStartData,
) context.Context {
	contexts := make([]context.Context, len(c.tracers))
	for i, tr := range c.tracers {
		if bt, ok := tr.(pgx.BatchTracer); ok {
			//nolint:fatcontext // nested context chaining across tracers is intentional
			ctx = bt.TraceBatchStart(ctx, conn, data)
		}
		contexts[i] = ctx
	}
	return context.WithValue(ctx, batchCtxKey{}, contexts)
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TraceBatchQuery(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceBatchQueryData,
) {
	contexts, _ := ctx.Value(batchCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		if bt, ok := tr.(pgx.BatchTracer); ok {
			tracerCtx := ctx
			if i < len(contexts) && contexts[i] != nil {
				tracerCtx = contexts[i]
			}
			bt.TraceBatchQuery(tracerCtx, conn, data)
		}
	}
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TraceBatchEnd(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceBatchEndData,
) {
	contexts, _ := ctx.Value(batchCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		if bt, ok := tr.(pgx.BatchTracer); ok {
			tracerCtx := ctx
			if i < len(contexts) && contexts[i] != nil {
				tracerCtx = contexts[i]
			}
			bt.TraceBatchEnd(tracerCtx, conn, data)
		}
	}
}

func (c *chainedTracer) TraceCopyFromStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceCopyFromStartData,
) context.Context {
	contexts := make([]context.Context, len(c.tracers))
	for i, tr := range c.tracers {
		if ct, ok := tr.(pgx.CopyFromTracer); ok {
			//nolint:fatcontext // nested context chaining across tracers is intentional
			ctx = ct.TraceCopyFromStart(ctx, conn, data)
		}
		contexts[i] = ctx
	}
	return context.WithValue(ctx, copyCtxKey{}, contexts)
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TraceCopyFromEnd(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TraceCopyFromEndData,
) {
	contexts, _ := ctx.Value(copyCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		if ct, ok := tr.(pgx.CopyFromTracer); ok {
			tracerCtx := ctx
			if i < len(contexts) && contexts[i] != nil {
				tracerCtx = contexts[i]
			}
			ct.TraceCopyFromEnd(tracerCtx, conn, data)
		}
	}
}

func (c *chainedTracer) TracePrepareStart(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TracePrepareStartData,
) context.Context {
	contexts := make([]context.Context, len(c.tracers))
	for i, tr := range c.tracers {
		if pt, ok := tr.(pgx.PrepareTracer); ok {
			//nolint:fatcontext // nested context chaining across tracers is intentional
			ctx = pt.TracePrepareStart(ctx, conn, data)
		}
		contexts[i] = ctx
	}
	return context.WithValue(ctx, prepareCtxKey{}, contexts)
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TracePrepareEnd(
	ctx context.Context,
	conn *pgx.Conn,
	data pgx.TracePrepareEndData,
) {
	contexts, _ := ctx.Value(prepareCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		if pt, ok := tr.(pgx.PrepareTracer); ok {
			tracerCtx := ctx
			if i < len(contexts) && contexts[i] != nil {
				tracerCtx = contexts[i]
			}
			pt.TracePrepareEnd(tracerCtx, conn, data)
		}
	}
}

func (c *chainedTracer) TraceConnectStart(
	ctx context.Context,
	data pgx.TraceConnectStartData,
) context.Context {
	contexts := make([]context.Context, len(c.tracers))
	for i, tr := range c.tracers {
		if cnt, ok := tr.(pgx.ConnectTracer); ok {
			//nolint:fatcontext // nested context chaining across tracers is intentional
			ctx = cnt.TraceConnectStart(ctx, data)
		}
		contexts[i] = ctx
	}
	return context.WithValue(ctx, connectCtxKey{}, contexts)
}

//nolint:contextcheck // per-tracer context restored from matching Start call
func (c *chainedTracer) TraceConnectEnd(
	ctx context.Context,
	data pgx.TraceConnectEndData,
) {
	contexts, _ := ctx.Value(connectCtxKey{}).([]context.Context)
	for i, tr := range c.tracers {
		if cnt, ok := tr.(pgx.ConnectTracer); ok {
			tracerCtx := ctx
			if i < len(contexts) && contexts[i] != nil {
				tracerCtx = contexts[i]
			}
			cnt.TraceConnectEnd(tracerCtx, data)
		}
	}
}
