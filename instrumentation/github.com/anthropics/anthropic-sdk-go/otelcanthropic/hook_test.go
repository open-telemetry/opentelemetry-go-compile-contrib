// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	setRequestConfigAccessors(
		func(v any) *http.Request { return v.(*mockRequestConfig).req },
		func(v any, ctx context.Context) {
			cfg := v.(*mockRequestConfig)
			cfg.req = cfg.req.WithContext(ctx)
		},
		func(v any) *url.URL { return v.(*mockRequestConfig).baseURL },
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
