// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v8

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func setupTestTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	return sr
}

// runCommandHook simulates go-redis v8's hooks.process execution order.
func runCommandHook(
	ctx context.Context,
	t *testing.T,
	hook redis.Hook,
	cmd redis.Cmder,
	fn func(context.Context, redis.Cmder) error,
) error {
	t.Helper()
	ctx, err := hook.BeforeProcess(ctx, cmd)
	require.NoError(t, err)
	if fn != nil {
		err = fn(ctx, cmd)
		if cmd != nil {
			cmd.SetErr(err)
		}
	}
	require.NoError(t, hook.AfterProcess(ctx, cmd))
	return err
}

// runPipelineHook simulates go-redis v8's hooks.processPipeline execution order.
func runPipelineHook(
	ctx context.Context,
	t *testing.T,
	hook redis.Hook,
	cmds []redis.Cmder,
	fn func(context.Context, []redis.Cmder) error,
) error {
	t.Helper()
	ctx, err := hook.BeforeProcessPipeline(ctx, cmds)
	require.NoError(t, err)
	if fn != nil {
		err = fn(ctx, cmds)
	}
	require.NoError(t, hook.AfterProcessPipeline(ctx, cmds))
	return err
}

func spanErrorType(span sdktrace.ReadOnlySpan) string {
	for _, attr := range span.Attributes() {
		if string(attr.Key) == "error.type" {
			return attr.Value.AsString()
		}
	}
	return ""
}

func TestGetRedisV8Statement(t *testing.T) {
	tests := []struct {
		name     string
		cmd      redis.Cmder
		expected string
	}{
		{
			name:     "GET command",
			cmd:      redis.NewCmd(context.Background(), "get", "mykey"),
			expected: "get mykey",
		},
		{
			name:     "SET command with value",
			cmd:      redis.NewCmd(context.Background(), "set", "mykey", "myvalue"),
			expected: "set mykey ?",
		},
		{
			name:     "HSET command",
			cmd:      redis.NewCmd(context.Background(), "hset", "myhash", "field1", "value1"),
			expected: "hset myhash ? ?",
		},
		{
			name:     "DEL command",
			cmd:      redis.NewCmd(context.Background(), "del", "key1", "key2"),
			expected: "del key1 ?",
		},
		{
			name:     "command with nil arg",
			cmd:      redis.NewCmd(context.Background(), "set", nil),
			expected: "set <nil>",
		},
		{
			name:     "AUTH StatusCmd",
			cmd:      redis.NewStatusCmd(context.Background(), "auth", "s3cret"),
			expected: "auth ?",
		},
		{
			name:     "AUTH username password",
			cmd:      redis.NewCmd(context.Background(), "auth", "default", "s3cret"),
			expected: "auth ? ?",
		},
		{
			name:     "HELLO without AUTH",
			cmd:      redis.NewCmd(context.Background(), "hello", 3),
			expected: "hello 3",
		},
		{
			name:     "HELLO AUTH password",
			cmd:      redis.NewCmd(context.Background(), "hello", 3, "auth", "default", "s3cret"),
			expected: "hello 3 auth ? ?",
		},
		{
			name:     "HELLO SETNAME client named auth then AUTH",
			cmd:      redis.NewCmd(context.Background(), "hello", 3, "setname", "auth", "auth", "user", "s3cret"),
			expected: "hello 3 setname auth auth ? ?",
		},
		{
			name:     "EVAL redacts script and all args",
			cmd:      redis.NewCmd(context.Background(), "eval", "return redis.call('get', KEYS[1])", 1, "key1"),
			expected: "eval ? ? ?",
		},
		{
			name:     "EVAL_RO redacts script and all args",
			cmd:      redis.NewCmd(context.Background(), "eval_ro", "return redis.call('get', KEYS[1])", 1, "key1"),
			expected: "eval_ro ? ? ?",
		},
		{
			name:     "ECHO redacts message",
			cmd:      redis.NewCmd(context.Background(), "echo", "secret"),
			expected: "echo ?",
		},
		{
			name:     "SLAVEOF redacts host and port",
			cmd:      redis.NewCmd(context.Background(), "slaveof", "10.0.0.1", 6379),
			expected: "slaveof ? ?",
		},
		{
			name:     "REPLICAOF redacts host and port",
			cmd:      redis.NewCmd(context.Background(), "replicaof", "10.0.0.1", 6379),
			expected: "replicaof ? ?",
		},
		{
			name:     "key named auth stays unredacted",
			cmd:      redis.NewCmd(context.Background(), "get", "auth", "token"),
			expected: "get auth ?",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getRedisV8Statement(tt.cmd)
			assert.Equal(t, tt.expected, got)
			assert.NotContains(t, got, "s3cret")
		})
	}
}

func TestRedisV8AppendArg(t *testing.T) {
	tests := []struct {
		name     string
		arg      any
		expected string
	}{
		{"nil", nil, "<nil>"},
		{"string", "hello", "hello"},
		{"int", 42, "42"},
		{"int8", int8(8), "8"},
		{"int16", int16(16), "16"},
		{"int32", int32(32), "32"},
		{"int64", int64(64), "64"},
		{"uint", uint(42), "42"},
		{"uint8", uint8(8), "8"},
		{"uint16", uint16(16), "16"},
		{"uint32", uint32(32), "32"},
		{"uint64", uint64(64), "64"},
		{"float32", float32(3.14), "3.14"},
		{"float64", float64(3.14159), "3.14159"},
		{"bool true", true, "true"},
		{"bool false", false, "false"},
		{"bytes valid utf8", []byte("hello"), "hello"},
		{"unsupported type", struct{}{}, "not_support_type"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Contains(t, string(redisV8AppendArg(nil, tt.arg)), tt.expected)
		})
	}

	now := time.Now()
	_, err := time.Parse(time.RFC3339Nano, string(redisV8AppendArg(nil, now)))
	require.NoError(t, err)

	assert.Equal(t, "<string>", string(redisV8AppendArg(nil, string([]byte{0xff, 0xfe}))))
	assert.Equal(t, "<byte>", string(redisV8AppendArg(nil, []byte{0xff, 0xfe})))
}

func TestRedisV8AppendArg_TruncatesPreservingUTF8(t *testing.T) {
	prefix := strings.Repeat("a", redisMaxArgBytes-1)
	s := prefix + "€" + strings.Repeat("b", 50)
	got := string(redisV8AppendArg(nil, s))

	assert.True(t, utf8.ValidString(got))
	assert.Equal(t, prefix+redisArgTruncatedSuffix, got)
}

func TestBeforeAfterProcess_CreatesSpan(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")

	cmd := redis.NewCmd(context.Background(), "set", "session:42", "s3cret-value")
	err := runCommandHook(context.Background(), t, hook, cmd, func(_ context.Context, _ redis.Cmder) error {
		return nil
	})
	require.NoError(t, err)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	assert.Equal(t, "set", span.Name())

	attrMap := make(map[string]any, len(span.Attributes()))
	for _, attr := range span.Attributes() {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}
	assert.Equal(t, "redis", attrMap["db.system.name"])
	assert.Equal(t, "set", attrMap["db.operation.name"])
	assert.Equal(t, "localhost", attrMap["server.address"])
	assert.Equal(t, int64(6379), attrMap["server.port"])
	assert.Equal(t, "set session:42 ?", attrMap["db.query.text"])
	assert.NotContains(t, attrMap["db.query.text"], "s3cret-value")
}

type echoedArgsError string

func (e echoedArgsError) Error() string { return string(e) }

func TestBeforeAfterProcess_RecordsAndSanitizesError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")
	echoedErr := echoedArgsError("ERR unknown command 'auth', with args beginning with: 'default' 's3cret-password'")

	cmd := redis.NewCmd(context.Background(), "auth", "default", "s3cret-password")
	err := runCommandHook(context.Background(), t, hook, cmd, func(_ context.Context, _ redis.Cmder) error {
		return echoedErr
	})
	require.Equal(t, echoedErr, err)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	span := spans[0]

	assert.Equal(t, codes.Error, span.Status().Code)
	assert.Equal(t, "ERR unknown command 'auth', with args beginning with: ?", span.Status().Description)
	assert.NotContains(t, span.Status().Description, "s3cret-password")
	const wantType = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/go-redis/redis/v8/otelcredis.echoedArgsError"
	assert.Equal(t, wantType, spanErrorType(span))
	require.Len(t, span.Events(), 1)
	assert.Equal(t, "exception", span.Events()[0].Name)

	// Network error also records full type.
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	cmd2 := redis.NewCmd(context.Background(), "get", "mykey")
	err = runCommandHook(context.Background(), t, hook, cmd2, func(_ context.Context, _ redis.Cmder) error {
		return opErr
	})
	require.Equal(t, opErr, err)
	require.Len(t, sr.Ended(), 2)
	assert.Equal(t, "*net.OpError", spanErrorType(sr.Ended()[1]))
}

func TestBeforeAfterProcess_RedisNilNotError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")

	cmd := redis.NewCmd(context.Background(), "get", "missing")
	err := runCommandHook(context.Background(), t, hook, cmd, func(_ context.Context, _ redis.Cmder) error {
		return redis.Nil
	})
	require.ErrorIs(t, err, redis.Nil)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, codes.Unset, spans[0].Status().Code)
	assert.Empty(t, spanErrorType(spans[0]))
}

func TestBeforeAfterProcess_DisabledAndNilSafe(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")

	cmd := redis.NewCmd(context.Background(), "get", "mykey")
	err := runCommandHook(context.Background(), t, hook, cmd, func(_ context.Context, _ redis.Cmder) error {
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, sr.Ended())

	// Nil context and nil cmd must not panic.
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
	assert.NotPanics(t, func() {
		//nolint:staticcheck // intentionally testing nil context safety
		ctx, bErr := hook.BeforeProcess(nil, cmd)
		assert.NoError(t, bErr)
		assert.NoError(t, hook.AfterProcess(ctx, cmd))
		//nolint:staticcheck // intentionally testing nil context safety
		assert.NoError(t, hook.AfterProcess(nil, cmd))
		assert.NoError(t, hook.AfterProcess(context.Background(), nil))
		_, bErr = hook.BeforeProcess(context.Background(), nil)
		assert.NoError(t, bErr)
	})
}

func TestBeforeAfterProcessPipeline_CreatesSpanAndTruncates(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")

	cmds := make([]redis.Cmder, 15)
	for i := range cmds {
		cmds[i] = redis.NewCmd(context.Background(), "get", "key")
	}
	err := runPipelineHook(context.Background(), t, hook, cmds, func(_ context.Context, _ []redis.Cmder) error {
		return nil
	})
	require.NoError(t, err)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "pipeline", spans[0].Name())

	attrMap := make(map[string]any, len(spans[0].Attributes()))
	for _, attr := range spans[0].Attributes() {
		attrMap[string(attr.Key)] = attr.Value.AsInterface()
	}
	assert.Equal(t, "redis", attrMap["db.system.name"])
	assert.Equal(t, "pipeline", attrMap["db.operation.name"])
	assert.Contains(t, attrMap["db.query.text"], "...")
}

func TestBeforeAfterProcessPipeline_CacheMissBeforeFailure(t *testing.T) {
	const secret = "private-payload"
	failure := errors.New("ERR unknown command 'x', with args beginning with: '" + secret + "'")
	for _, tc := range []struct {
		name      string
		results   []error
		wantError bool
	}{
		{"miss then success", []error{redis.Nil, nil}, false},
		{"only misses", []error{redis.Nil, redis.Nil}, false},
		{"miss then failure", []error{redis.Nil, failure}, true},
		{"success then miss then failures", []error{nil, redis.Nil, failure, errors.New("second failure")}, true},
		{"failure then miss", []error{failure, redis.Nil}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")
			sr := setupTestTracer(t)
			ctx := t.Context()
			cmds := make([]redis.Cmder, len(tc.results))
			for i := range cmds {
				cmds[i] = redis.NewCmd(ctx, "get", "key")
			}
			hook := newOtelRedisHook("localhost:6379", "tcp")
			err := runPipelineHook(ctx, t, hook, cmds, func(_ context.Context, batch []redis.Cmder) error {
				for i, r := range tc.results {
					batch[i].SetErr(r)
				}
				return nil
			})
			require.NoError(t, err)

			spans := sr.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			if !tc.wantError {
				assert.Equal(t, codes.Unset, span.Status().Code)
				assert.Empty(t, spanErrorType(span))
				assert.Empty(t, span.Events())
				return
			}
			assert.Equal(t, codes.Error, span.Status().Code)
			assert.Contains(t, span.Status().Description, "unknown command")
			assert.NotContains(t, span.Status().Description, secret)
			assert.Equal(t, "*errors.errorString", spanErrorType(span))
			require.Len(t, span.Events(), 1)
		})
	}
}

func TestBeforeAfterProcessPipeline_DisabledAndNilSafe(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "redis")

	sr := setupTestTracer(t)
	hook := newOtelRedisHook("localhost:6379", "tcp")

	cmds := []redis.Cmder{redis.NewCmd(context.Background(), "get", "key1")}
	require.NoError(t, runPipelineHook(context.Background(), t, hook, cmds, nil))
	assert.Empty(t, sr.Ended())

	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
	assert.NotPanics(t, func() {
		//nolint:staticcheck // intentionally testing nil context safety
		ctx, err := hook.BeforeProcessPipeline(nil, cmds)
		assert.NoError(t, err)
		assert.NoError(t, hook.AfterProcessPipeline(ctx, cmds))
		//nolint:staticcheck // intentionally testing nil context safety
		assert.NoError(t, hook.AfterProcessPipeline(nil, cmds))
		assert.NoError(t, hook.AfterProcessPipeline(context.Background(), nil))
	})
}
