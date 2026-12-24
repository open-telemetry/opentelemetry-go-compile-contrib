// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v8

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-redis/redis/v8"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc-contrib/instrumentation/github.com/go-redis/redis/v8/otelcredis/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

func redisTracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer(
		instrumentationName,
		trace.WithInstrumentationVersion(runtime.ModuleVersion()),
	)
}

type redisSpanKey struct{}

const (
	redisAuthCmd         = "auth"
	redisHelloCmd        = "hello"
	redisEvalCmd         = "eval"
	redisEvalROCmd       = "eval_ro"
	redisEchoCmd         = "echo"
	redisSlaveOfCmd      = "slaveof"
	redisReplicaOfCmd    = "replicaof"
	redisSetNameOption   = "setname"
	redisQueryTextRedact = "?"
	// redisValueArgsStart is the index at which a command's data-value
	// arguments conventionally begin: args[0] is the command name, args[1]
	// is the key. EVAL, AUTH, and the pipeline pseudo-command carry other
	// data at args[1]; see redisV8RedactRange.
	redisValueArgsStart    = 2
	redisErrArgsEchoMarker = "with args beginning with:"
	// redisMaxArgBytes caps each unredacted argument in db.query.text so
	// large keys or payloads do not produce unbounded span attributes while
	// still accommodating normal structured Redis keys and pipeline summaries.
	redisStatementInitCap   = 64
	redisDecimalBase        = 10
	redisFloatBitSize       = 64
	redisMaxArgBytes        = 256
	redisArgTruncatedSuffix = "..."
	redisPipelineCmdCap     = 10
)

type otelRedisHook struct {
	Addr    string
	Network string
}

func newOtelRedisHook(addr, network string) *otelRedisHook {
	return &otelRedisHook{
		Addr:    addr,
		Network: network,
	}
}

func (o *otelRedisHook) BeforeProcess(ctx context.Context, cmd redis.Cmder) (context.Context, error) {
	// go-redis calls hooks directly rather than through an otelc trampoline, so
	// skip telemetry when runtime.Ready() is false (e.g. during init).
	if !runtime.Ready() {
		return ctx, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !(redisClientEnabler{}).Enable() {
		runtime.Logger().DebugContext(ctx, "Redis Client instrumentation disabled")
		return ctx, nil
	}
	if cmd == nil {
		return ctx, nil
	}

	fullName := cmd.FullName()
	request := semconv.RedisRequest{
		Endpoint:  o.Addr,
		Network:   o.Network,
		FullName:  fullName,
		Statement: getRedisV8Statement(cmd),
	}
	attrs := semconv.RedisClientRequestTraceAttrs(request)

	//nolint:spancheck // span is ended in AfterProcess
	ctx, span := redisTracer().Start(ctx,
		fullName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	//nolint:spancheck // span is stored on ctx for AfterProcess
	return context.WithValue(ctx, redisSpanKey{}, span), nil
}

func (*otelRedisHook) AfterProcess(ctx context.Context, cmd redis.Cmder) error {
	if ctx == nil {
		return nil
	}
	span, ok := ctx.Value(redisSpanKey{}).(trace.Span)
	if !ok || span == nil {
		return nil
	}
	defer span.End()

	if cmd == nil {
		return nil
	}
	if err := cmd.Err(); err != nil && !errors.Is(err, redis.Nil) {
		recordRedisError(span, err)
	}
	return nil
}

func (o *otelRedisHook) BeforeProcessPipeline(ctx context.Context, cmds []redis.Cmder) (context.Context, error) {
	if !runtime.Ready() {
		return ctx, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !(redisClientEnabler{}).Enable() {
		runtime.Logger().DebugContext(ctx, "Redis Client instrumentation disabled")
		return ctx, nil
	}

	cmd := redis.NewCmd(ctx, "pipeline", pipelineSummary(cmds))
	fullName := cmd.FullName()
	request := semconv.RedisRequest{
		Endpoint:  o.Addr,
		Network:   o.Network,
		FullName:  fullName,
		Statement: getRedisV8Statement(cmd),
	}
	attrs := semconv.RedisClientRequestTraceAttrs(request)

	//nolint:spancheck // span is ended in AfterProcessPipeline
	ctx, span := redisTracer().Start(ctx,
		fullName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)
	//nolint:spancheck // span is stored on ctx for AfterProcessPipeline
	return context.WithValue(ctx, redisSpanKey{}, span), nil
}

func (*otelRedisHook) AfterProcessPipeline(ctx context.Context, cmds []redis.Cmder) error {
	if ctx == nil {
		return nil
	}
	span, ok := ctx.Value(redisSpanKey{}).(trace.Span)
	if !ok || span == nil {
		return nil
	}
	defer span.End()

	if span.IsRecording() {
		if failure := pipelineFailure(cmds); failure != nil {
			recordRedisError(span, failure)
		}
	}
	return nil
}

func pipelineSummary(cmds []redis.Cmder) string {
	var b strings.Builder
	limit := min(len(cmds), redisPipelineCmdCap)
	for i := range limit {
		if cmds[i] == nil {
			continue
		}
		_, _ = b.WriteString(cmds[i].FullName())
		_ = b.WriteByte('/')
	}
	if len(cmds) > redisPipelineCmdCap {
		_, _ = b.WriteString("...")
	}
	return b.String()
}

// go-redis returns the first command error, so a cache miss can hide a
// later failure. Inspect every command and ignore redis.Nil cache misses.
func pipelineFailure(cmds []redis.Cmder) error {
	for _, cmd := range cmds {
		if cmd == nil {
			continue
		}
		if cmdErr := cmd.Err(); cmdErr != nil && !errors.Is(cmdErr, redis.Nil) {
			return cmdErr
		}
	}
	return nil
}

func getRedisV8Statement(cmd redis.Cmder) string {
	args := cmd.Args()
	rng := redisV8RedactRange(cmd.Name(), args)

	b := make([]byte, 0, redisStatementInitCap)
	for i, arg := range args {
		if i > 0 {
			b = append(b, ' ')
		}
		if i >= rng.start && i < rng.end {
			b = append(b, redisQueryTextRedact...)
			continue
		}
		b = redisV8AppendArg(b, arg)
	}

	return string(b)
}

// recordRedisError records a sanitized error on the span so that Redis
// unknown-command replies that echo command arguments do not leak redacted
// values. error.type is taken from err itself, as the sanitized copy is a
// plain error whose type says nothing about the failure.
func recordRedisError(span trace.Span, err error) {
	sanitized := sanitizeRedisError(err)
	span.RecordError(sanitized)
	span.SetAttributes(otelsemconv.ErrorType(err))
	span.SetStatus(codes.Error, sanitized.Error())
}

func sanitizeRedisError(err error) error {
	if err == nil {
		return nil
	}
	before, _, ok := strings.Cut(err.Error(), redisErrArgsEchoMarker)
	if !ok {
		return err
	}
	return errors.New(before + redisErrArgsEchoMarker + " " + redisQueryTextRedact)
}

type redactRange struct {
	start int
	end   int
}

// redisV8RedactRange returns the half-open index range of arguments to redact in db.query.text.
func redisV8RedactRange(name string, args []any) redactRange {
	switch name {
	case redisAuthCmd:
		if len(args) > 1 {
			return redactRange{start: 1, end: len(args)}
		}
	case redisHelloCmd:
		if i := redisV8HelloAuthIndex(args); i >= 0 {
			// Redact to the end: a crafted HELLO can repeat the AUTH block.
			return redactRange{start: i + 1, end: len(args)}
		}
	case redisEvalCmd, redisEvalROCmd, redisEchoCmd, redisSlaveOfCmd, redisReplicaOfCmd:
		if len(args) > 1 {
			return redactRange{start: 1, end: len(args)}
		}
	default:
		if len(args) > redisValueArgsStart {
			return redactRange{start: redisValueArgsStart, end: len(args)}
		}
	}
	return redactRange{}
}

func redisV8HelloAuthIndex(args []any) int {
	for i := 1; i < len(args); i++ {
		if !redisV8ArgEqualFold(args[i], redisAuthCmd) {
			continue
		}
		if i > 1 && redisV8ArgEqualFold(args[i-1], redisSetNameOption) {
			continue
		}
		return i
	}
	return -1
}

func redisV8ArgEqualFold(v any, s string) bool {
	switch a := v.(type) {
	case string:
		return strings.EqualFold(a, s)
	case []byte:
		return strings.EqualFold(string(a), s)
	default:
		return false
	}
}

func redisV8AppendArg(b []byte, v any) []byte {
	switch v := v.(type) {
	case nil:
		return append(b, "<nil>"...)
	case string:
		if utf8.ValidString(v) {
			return appendTruncatedUTF8(b, v)
		}
		return append(b, "<string>"...)
	case []byte:
		if utf8.Valid(v) {
			return appendTruncatedUTF8(b, v)
		}
		return append(b, "<byte>"...)
	case int:
		return strconv.AppendInt(b, int64(v), redisDecimalBase)
	case int8:
		return strconv.AppendInt(b, int64(v), redisDecimalBase)
	case int16:
		return strconv.AppendInt(b, int64(v), redisDecimalBase)
	case int32:
		return strconv.AppendInt(b, int64(v), redisDecimalBase)
	case int64:
		return strconv.AppendInt(b, v, redisDecimalBase)
	case uint:
		return strconv.AppendUint(b, uint64(v), redisDecimalBase)
	case uint8:
		return strconv.AppendUint(b, uint64(v), redisDecimalBase)
	case uint16:
		return strconv.AppendUint(b, uint64(v), redisDecimalBase)
	case uint32:
		return strconv.AppendUint(b, uint64(v), redisDecimalBase)
	case uint64:
		return strconv.AppendUint(b, v, redisDecimalBase)
	case float32:
		return strconv.AppendFloat(b, float64(v), 'f', -1, redisFloatBitSize)
	case float64:
		return strconv.AppendFloat(b, v, 'f', -1, redisFloatBitSize)
	case bool:
		if v {
			return append(b, "true"...)
		}
		return append(b, "false"...)
	case time.Time:
		return v.AppendFormat(b, time.RFC3339Nano)
	default:
		return append(b, "not_support_type"...)
	}
}

// appendTruncatedUTF8 appends s to b, capping the appended text at
// redisMaxArgBytes on a valid UTF-8 rune boundary and appending
// redisArgTruncatedSuffix when truncated.
func appendTruncatedUTF8[T ~string | ~[]byte](b []byte, s T) []byte {
	if len(s) <= redisMaxArgBytes {
		return append(b, s...)
	}
	limit := redisMaxArgBytes
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	b = append(b, s[:limit]...)
	return append(b, redisArgTruncatedSuffix...)
}
