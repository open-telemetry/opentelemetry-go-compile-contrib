// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v8

import (
	"context"
	"testing"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// Nothing listens on this address, so commands fail at dial time but still
// produce spans.
const (
	unreachableAddr = "127.0.0.1:1"
	unreachableHost = "127.0.0.1"
	unreachablePort = 1
)

func failFastOptions() *redis.Options {
	return &redis.Options{
		Addr:        unreachableAddr,
		DialTimeout: 50 * time.Millisecond,
		MaxRetries:  -1,
	}
}

func newRecordingClient(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	return setupTestTracer(t)
}

func pingAndCollect(t *testing.T, ping func(context.Context) error, sr *tracetest.SpanRecorder) []tracetest.SpanStub {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	_ = ping(ctx)

	return tracetest.SpanStubsFromReadOnlySpans(sr.Ended())
}

func assertRedisSpan(t *testing.T, spans []tracetest.SpanStub, wantHost string, wantPort int) {
	t.Helper()
	var clientSpans int
	for _, span := range spans {
		if span.SpanKind != trace.SpanKindClient {
			continue
		}
		clientSpans++
		attrs := make(map[string]any, len(span.Attributes))
		for _, attr := range span.Attributes {
			attrs[string(attr.Key)] = attr.Value.AsInterface()
		}
		assert.Equal(t, "redis", attrs[string(semconv.DBSystemNameKey)])
		if wantHost == "" {
			assert.NotContains(t, attrs, string(semconv.ServerAddressKey))
			assert.NotContains(t, attrs, string(semconv.ServerPortKey))
			continue
		}
		assert.Equal(t, wantHost, attrs[string(semconv.ServerAddressKey)])
		assert.Equal(t, int64(wantPort), attrs[string(semconv.ServerPortKey)])
	}
	require.Positive(t, clientSpans, "expected a Redis client span")
}

func TestAfterNewRedisClientV8_AttachesHook(t *testing.T) {
	sr := newRecordingClient(t)

	client := redis.NewClient(failFastOptions())
	t.Cleanup(func() { _ = client.Close() })

	afterNewRedisClientV8(hooktest.NewMockHookContext(), client)

	spans := pingAndCollect(t, func(ctx context.Context) error {
		return client.Ping(ctx).Err()
	}, sr)
	assertRedisSpan(t, spans, unreachableHost, unreachablePort)
}

func TestAfterNewRedisClientV8_WithTimeoutInheritsHook(t *testing.T) {
	sr := newRecordingClient(t)

	client := redis.NewClient(failFastOptions())
	t.Cleanup(func() { _ = client.Close() })
	afterNewRedisClientV8(hooktest.NewMockHookContext(), client)

	clone := client.WithTimeout(time.Minute)
	t.Cleanup(func() { _ = clone.Close() })

	spans := pingAndCollect(t, func(ctx context.Context) error {
		return clone.Ping(ctx).Err()
	}, sr)
	require.Len(t, spans, 1, "WithTimeout clone should inherit the hook once")
	assertRedisSpan(t, spans, unreachableHost, unreachablePort)
}

func TestAfterNewSentinelClientV8_AttachesHook(t *testing.T) {
	sr := newRecordingClient(t)
	opt := failFastOptions()
	sentinel := redis.NewSentinelClient(opt)
	t.Cleanup(func() { _ = sentinel.Close() })

	afterNewSentinelClientV8(hooktest.NewMockHookContext(opt), sentinel)
	spans := pingAndCollect(t, func(ctx context.Context) error {
		return sentinel.Ping(ctx).Err()
	}, sr)
	assertRedisSpan(t, spans, unreachableHost, unreachablePort)
}

func TestAfterClientConnV8_AttachesHook(t *testing.T) {
	sr := newRecordingClient(t)
	client := redis.NewClient(failFastOptions())
	t.Cleanup(func() { _ = client.Close() })
	conn := client.Conn(context.Background())
	t.Cleanup(func() { _ = conn.Close() })

	afterClientConnV8(hooktest.NewMockHookContext(client, context.Background()), conn)
	spans := pingAndCollect(t, func(ctx context.Context) error {
		return conn.Ping(ctx).Err()
	}, sr)
	require.Len(t, spans, 1, "Conn should produce exactly one span")
	assertRedisSpan(t, spans, unreachableHost, unreachablePort)
}

func TestAfterNewFailOverRedisClientV8_Unresolved(t *testing.T) {
	sr := newRecordingClient(t)

	client := redis.NewFailoverClient(&redis.FailoverOptions{
		MasterName:    "mymaster",
		SentinelAddrs: []string{unreachableAddr},
		DialTimeout:   50 * time.Millisecond,
		MaxRetries:    -1,
	})
	t.Cleanup(func() { _ = client.Close() })

	afterNewFailOverRedisClientV8(hooktest.NewMockHookContext(), client)

	spans := pingAndCollect(t, func(ctx context.Context) error {
		return client.Ping(ctx).Err()
	}, sr)
	assertRedisSpan(t, spans, "", 0)
}

func TestClientHookGuards_NilSafe(t *testing.T) {
	assert.NotPanics(t, func() {
		afterNewRedisClientV8(nil, nil)
		afterNewFailOverRedisClientV8(nil, nil)
		afterNewSentinelClientV8(nil, nil)
		afterClientConnV8(nil, nil)
	})
}

func TestRedisClientEnabler(t *testing.T) {
	tests := []struct {
		name     string
		setupEnv func(t *testing.T)
		expected bool
	}{
		{
			name: "enabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "redis")
			},
			expected: true,
		},
		{
			name: "disabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "redis")
			},
			expected: false,
		},
		{
			name: "not in enabled list",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			expected: false,
		},
		{
			name:     "default enabled when no env set",
			setupEnv: func(_ *testing.T) {},
			expected: true,
		},
		{
			name: "enabled with multiple instrumentations",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,redis,grpc")
			},
			expected: true,
		},
		{
			name: "disabled with multiple instrumentations",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "redis,grpc")
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupEnv(t)
			assert.Equal(t, tt.expected, (redisClientEnabler{}).Enable())
		})
	}
}

func TestInstrumentationConstants(t *testing.T) {
	assert.Equal(
		t,
		"go.opentelemetry.io/otelc-contrib/instrumentation/github.com/go-redis/redis/v8/otelcredis",
		instrumentationName,
	)
	assert.Equal(t, "redis", instrumentationKey)
}

func TestAfterNewRedisClientV8_ExplicitUnixNetwork(t *testing.T) {
	for _, addr := range []string{"otelc-redis-test.sock", "./otelc-redis-test.sock", "@otelc-redis-test"} {
		t.Run(addr, func(t *testing.T) {
			sr := newRecordingClient(t)
			opt := failFastOptions()
			opt.Network = "unix"
			opt.Addr = addr
			client := redis.NewClient(opt)
			t.Cleanup(func() { _ = client.Close() })

			afterNewRedisClientV8(hooktest.NewMockHookContext(), client)

			spans := pingAndCollect(t, func(ctx context.Context) error {
				return client.Ping(ctx).Err()
			}, sr)
			require.NotEmpty(t, spans)
			for _, span := range spans {
				attrs := make(map[string]any, len(span.Attributes))
				for _, attr := range span.Attributes {
					attrs[string(attr.Key)] = attr.Value.AsInterface()
				}
				assert.Equal(t, addr, attrs[string(semconv.ServerAddressKey)])
				assert.NotContains(t, attrs, string(semconv.ServerPortKey))
				assert.Equal(t, "unix", attrs[string(semconv.NetworkTransportKey)])
			}
		})
	}
}

func TestAfterNewSentinelClientV8_ExplicitUnixNetwork(t *testing.T) {
	sr := newRecordingClient(t)
	opt := failFastOptions()
	opt.Network = "unix"
	opt.Addr = "sentinel.sock"
	sentinel := redis.NewSentinelClient(opt)
	t.Cleanup(func() { _ = sentinel.Close() })

	afterNewSentinelClientV8(hooktest.NewMockHookContext(opt), sentinel)
	spans := pingAndCollect(t, func(ctx context.Context) error {
		return sentinel.Ping(ctx).Err()
	}, sr)
	require.NotEmpty(t, spans)
	for _, span := range spans {
		attrs := make(map[string]any, len(span.Attributes))
		for _, attr := range span.Attributes {
			attrs[string(attr.Key)] = attr.Value.AsInterface()
		}
		assert.Equal(t, "sentinel.sock", attrs[string(semconv.ServerAddressKey)])
		assert.Equal(t, "unix", attrs[string(semconv.NetworkTransportKey)])
	}
}
