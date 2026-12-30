// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func TestBeforeNewClient_Disabled(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "")
	hasSDKOpenTelemetry.Store(false)
	t.Cleanup(func() { hasSDKOpenTelemetry.Store(false) })

	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	assert.False(t, hasSDKOpenTelemetry.Load())
	assert.Empty(t, os.Getenv(sdkOpenTelemetryEnv))
}

func TestBeforeNewClient_Enabled(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "")
	hasSDKOpenTelemetry.Store(false)
	t.Cleanup(func() { hasSDKOpenTelemetry.Store(false) })

	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	assert.True(t, hasSDKOpenTelemetry.Load())
	assert.Equal(t, "false", os.Getenv(sdkOpenTelemetryEnv))
	assert.False(t, sdkNativeTracingActive())
}

func TestBeforeNewClient_SDKOpenTelemetryExplicitlyEnabled(t *testing.T) {
	for _, envVal := range []string{"true", "1", "yes"} {
		t.Run(envVal, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
			t.Setenv(sdkOpenTelemetryEnv, envVal)
			hasSDKOpenTelemetry.Store(false)
			t.Cleanup(func() { hasSDKOpenTelemetry.Store(false) })

			ictx := hooktest.NewMockHookContext()
			BeforeNewClient(ictx)
			assert.True(t, hasSDKOpenTelemetry.Load())
			assert.Equal(t, envVal, os.Getenv(sdkOpenTelemetryEnv))
			assert.True(t, sdkNativeTracingActive())
		})
	}
}

func TestBeforeNewClient_SDKOpenTelemetryExplicitlyDisabled(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "false")
	hasSDKOpenTelemetry.Store(false)
	t.Cleanup(func() { hasSDKOpenTelemetry.Store(false) })

	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	assert.True(t, hasSDKOpenTelemetry.Load())
	assert.Equal(t, "false", os.Getenv(sdkOpenTelemetryEnv))
	assert.False(t, sdkNativeTracingActive())
}

func TestDisableSDKOpenTelemetry_RecordsWhoDisabled(t *testing.T) {
	// Other tests create clients, which sets the flag for the whole process.
	sdkTracingDisabledByOtelc.Store(false)
	t.Cleanup(func() { sdkTracingDisabledByOtelc.Store(false) })

	t.Setenv(sdkOpenTelemetryEnv, "false")
	disableSDKOpenTelemetry()
	assert.False(t, sdkTracingDisabledByOtelc.Load(), "a user-set value must not be claimed by otelc")

	t.Setenv(sdkOpenTelemetryEnv, "")
	disableSDKOpenTelemetry()
	assert.True(t, sdkTracingDisabledByOtelc.Load())
}

type mockRequestConfig struct {
	req              *http.Request
	baseURL          *url.URL
	body             io.Reader
	responseBodyInto any
}

func installMockRequestConfigAccessors(t *testing.T) {
	t.Helper()
	prev := rcAccessors
	t.Cleanup(func() { rcAccessors = prev })
	setRequestConfigRequestAccessors(
		func(v any) *http.Request { return v.(*mockRequestConfig).req },
		func(v any, ctx context.Context) {
			cfg := v.(*mockRequestConfig)
			cfg.req = cfg.req.WithContext(ctx)
		},
		func(v any) *url.URL { return v.(*mockRequestConfig).baseURL },
	)
	setRequestConfigBodyAccessors(
		func(v any) io.Reader { return v.(*mockRequestConfig).body },
		func(v any, r io.Reader) { v.(*mockRequestConfig).body = r },
		func(v any) any { return v.(*mockRequestConfig).responseBodyInto },
	)
}

func TestExecuteHooks_SuccessAndError(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "false")
	installMockRequestConfigAccessors(t)

	sr := setupTestTracer(t)
	// Prevent initInstrumentation() from overwriting the test tracer/meter.
	initOnce.Do(func() {})
	t.Cleanup(func() { initOnce = sync.Once{} })

	baseURL, err := url.Parse("http://127.0.0.1:8080")
	require.NoError(t, err)

	t.Run("success", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		msg := &sdk.Message{
			ID:         "msg-exec-1",
			Model:      sdk.Model("claude-sonnet-4-5"),
			StopReason: sdk.StopReasonEndTurn,
			Usage: sdk.Usage{
				InputTokens:  12,
				OutputTokens: 8,
			},
		}
		cfg := &mockRequestConfig{
			req:              req,
			baseURL:          baseURL,
			body:             bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: msg,
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		AfterExecute(ictx, nil)

		spans := sr.Ended()
		require.Len(t, spans, 1)
		assert.Equal(t, "chat claude-sonnet-4-5", spans[0].Name())
		assert.Contains(t, spans[0].Attributes(), attribute.String("gen_ai.response.id", "msg-exec-1"))
		assert.Contains(t, spans[0].Attributes(), attribute.Int64("gen_ai.usage.total_tokens", 20))
	})

	t.Run("api_error", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		cfg := &mockRequestConfig{
			req:     req,
			baseURL: baseURL,
			body:    bytes.NewReader([]byte(`{"model":"claude-sonnet-4-5"}`)),
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		AfterExecute(ictx, &sdk.Error{
			StatusCode: http.StatusInternalServerError,
			Request:    req,
			Response:   &http.Response{StatusCode: http.StatusInternalServerError, Status: "500 Internal Server Error"},
		})

		spans := sr.Ended()
		require.Len(t, spans, 2)
		assert.Equal(t, codes.Error, spans[1].Status().Code)
		assert.Contains(t, spans[1].Attributes(), attribute.String("error.type", "500"))
	})

	t.Run("generic_error_and_missing_state", func(t *testing.T) {
		// Missing state should be a safe no-op.
		AfterExecute(hooktest.NewMockHookContext(), nil)

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		cfg := &mockRequestConfig{
			req:     req,
			baseURL: nil, // falls back to req.URL
			body:    strings.NewReader(`{"model":"claude-sonnet-4-5"}`),
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		// Body should remain readable after BeforeExecute.
		reRead, readErr := io.ReadAll(cfg.body)
		require.NoError(t, readErr)
		assert.Contains(t, string(reRead), "claude-sonnet-4-5")

		AfterExecute(ictx, errors.New("connection reset"))
		spans := sr.Ended()
		last := spans[len(spans)-1]
		assert.Equal(t, codes.Error, last.Status().Code)
		assert.Equal(t, "connection reset", last.Status().Description)
	})

	t.Run("count_tokens_and_cache_usage", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
		cfg := &mockRequestConfig{
			req:              req,
			baseURL:          baseURL,
			body:             io.NopCloser(strings.NewReader(`{"model":"claude-sonnet-4-5"}`)),
			responseBodyInto: &sdk.MessageTokensCount{InputTokens: 42},
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		// ReadCloser should remain readable and closable.
		rc, ok := cfg.body.(io.ReadCloser)
		require.True(t, ok)
		reRead, readErr := io.ReadAll(rc)
		require.NoError(t, readErr)
		require.NoError(t, rc.Close())
		assert.Contains(t, string(reRead), "claude-sonnet-4-5")

		AfterExecute(ictx, nil)
		spans := sr.Ended()
		last := spans[len(spans)-1]
		assert.Equal(t, "count_tokens claude-sonnet-4-5", last.Name())
		assert.Contains(t, last.Attributes(), attribute.Int64("gen_ai.usage.input_tokens", 42))

		// Also verify cache token attributes on Message.
		msgReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		msgCfg := &mockRequestConfig{
			req:     msgReq,
			baseURL: baseURL,
			body:    bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: &sdk.Message{
				ID:         "msg-cache",
				Model:      sdk.Model("claude-sonnet-4-5"),
				StopReason: sdk.StopReasonEndTurn,
				Usage: sdk.Usage{
					InputTokens:              10,
					OutputTokens:             5,
					CacheReadInputTokens:     3,
					CacheCreationInputTokens: 2,
				},
			},
		}
		msgIctx := hooktest.NewMockHookContext()
		BeforeExecute(msgIctx, msgCfg)
		AfterExecute(msgIctx, nil)
		spans = sr.Ended()
		last = spans[len(spans)-1]
		assert.Contains(t, last.Attributes(), attribute.Int64("gen_ai.usage.input_tokens", 15))
		assert.Contains(t, last.Attributes(), attribute.Int64("gen_ai.usage.cache_read.input_tokens", 3))
		assert.Contains(t, last.Attributes(), attribute.Int64("gen_ai.usage.cache_creation.input_tokens", 2))
	})

	t.Run("json_fallback_responses_and_nil_dst", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		cfg := &mockRequestConfig{
			req:     req,
			baseURL: baseURL,
			body:    bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: map[string]any{
				"id":          "msg-json",
				"model":       "claude-sonnet-4-5",
				"stop_reason": "end_turn",
				"usage": map[string]any{
					"input_tokens":  7,
					"output_tokens": 3,
				},
			},
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		AfterExecute(ictx, nil)
		spans := sr.Ended()
		last := spans[len(spans)-1]
		assert.Contains(t, last.Attributes(), attribute.String("gen_ai.response.id", "msg-json"))

		ctReq := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", nil)
		ctCfg := &mockRequestConfig{
			req:              ctReq,
			baseURL:          baseURL,
			body:             bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: map[string]any{"input_tokens": 19},
		}
		ctIctx := hooktest.NewMockHookContext()
		BeforeExecute(ctIctx, ctCfg)
		AfterExecute(ctIctx, nil)
		spans = sr.Ended()
		last = spans[len(spans)-1]
		assert.Contains(t, last.Attributes(), attribute.Int64("gen_ai.usage.input_tokens", 19))

		// nil responseBodyInto should still end span cleanly.
		nilReq := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		nilCfg := &mockRequestConfig{
			req:              nilReq,
			baseURL:          baseURL,
			body:             bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: nil,
		}
		nilIctx := hooktest.NewMockHookContext()
		BeforeExecute(nilIctx, nilCfg)
		AfterExecute(nilIctx, nil)
		assert.Len(t, sr.Ended(), len(spans)+1)
	})

	t.Run("duration_metric", func(t *testing.T) {
		reader := setupTestMeter(t)
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		cfg := &mockRequestConfig{
			req:              req,
			baseURL:          baseURL,
			body:             bytes.NewBufferString(`{"model":"claude-sonnet-4-5"}`),
			responseBodyInto: &sdk.Message{ID: "msg-exec-2", Model: sdk.Model("claude-sonnet-4-5")},
		}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, cfg)
		AfterExecute(ictx, nil)

		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(context.Background(), &rm))
		require.NotEmpty(t, rm.ScopeMetrics)
	})
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func TestExecuteHooks_SkipsAndBoundedBody(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "false")
	installMockRequestConfigAccessors(t)

	sr := setupTestTracer(t)
	initOnce.Do(func() {})
	t.Cleanup(func() { initOnce = sync.Once{} })

	cases := []struct {
		name string
		cfg  *mockRequestConfig
	}{
		{name: "nil_req", cfg: &mockRequestConfig{body: bytes.NewBufferString(`{"model":"x"}`)}},
		{name: "nil_body", cfg: &mockRequestConfig{req: httptest.NewRequest(http.MethodPost, "/v1/messages", nil)}},
		{
			name: "unknown_op",
			cfg: &mockRequestConfig{
				req:  httptest.NewRequest(http.MethodGet, "/v1/models", nil),
				body: bytes.NewBufferString(`{"model":"x"}`),
			},
		},
		{
			name: "read_error",
			cfg: &mockRequestConfig{
				req:  httptest.NewRequest(http.MethodPost, "/v1/messages", nil),
				body: errReader{},
			},
		},
		{
			name: "empty_model",
			cfg: &mockRequestConfig{
				req:  httptest.NewRequest(http.MethodPost, "/v1/messages", nil),
				body: bytes.NewBufferString(`{}`),
			},
		},
		{
			name: "streaming",
			cfg: &mockRequestConfig{
				req:  httptest.NewRequest(http.MethodPost, "/v1/messages", nil),
				body: bytes.NewBufferString(`{"model":"claude-sonnet-4-5","stream":true}`),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ictx := hooktest.NewMockHookContext()
			BeforeExecute(ictx, tc.cfg)
			assert.Nil(t, ictx.GetData())
		})
	}
	assert.Empty(t, sr.Ended())

	t.Run("disabled_and_nil_accessors", func(t *testing.T) {
		prev := rcAccessors
		rcAccessors = requestConfigAccessors{}
		ictx := hooktest.NewMockHookContext()
		BeforeExecute(ictx, &mockRequestConfig{})
		assert.Nil(t, ictx.GetData())
		rcAccessors = prev

		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "ANTHROPIC")
		BeforeExecute(ictx, &mockRequestConfig{})
		assert.Nil(t, ictx.GetData())
	})

	t.Run("bounded_buffer_truncation", func(t *testing.T) {
		oversize := bytes.Repeat([]byte("a"), maxRequestBodySize+16)
		buf := bytes.NewBuffer(oversize)
		raw, err := readBoundedRequestBody(buf, func(io.Reader) {})
		require.NoError(t, err)
		assert.Len(t, raw, maxRequestBodySize)
	})
}
