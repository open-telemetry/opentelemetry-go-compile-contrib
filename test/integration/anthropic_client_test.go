// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/mod/semver"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestAnthropicClient(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "anthropicclient", "go", "build", "-a")

	testCases := []struct {
		name          string
		model         string
		cacheRead     int64
		cacheCreation int64
	}{
		{
			name:  "messages",
			model: "claude-sonnet-4-5",
		},
		{
			name:          "messages_with_prompt_cache",
			model:         "claude-sonnet-4-5",
			cacheRead:     7,
			cacheCreation: 3,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f := testutil.NewTestFixture(t)
			server := startMockAnthropicServer(t, tc.cacheRead, tc.cacheCreation)

			f.Run("anthropicclient",
				fmt.Sprintf("-addr=%s", server.URL),
				"-api-key=test-key",
				fmt.Sprintf("-model=%s", tc.model),
			)

			// Anthropic's input_tokens excludes cache tokens; the
			// instrumentation folds them back in.
			inputTokens := int64(10) + tc.cacheRead + tc.cacheCreation
			outputTokens := int64(20)

			span := f.RequireSingleSpan()
			testutil.RequireGenAIClientSemconv(
				t,
				span,
				"anthropic",                     // system
				"chat",                          // operationName
				tc.model,                        // requestModel
				"local",                         // providerName (127.0.0.1 maps to "local")
				server.Listener.Addr().String(), // serverEndpoint
				"msg-test-123",                  // responseID
				tc.model,                        // responseModel
				[]string{"end_turn"},            // finishReasons
				inputTokens,
				outputTokens,
				inputTokens+outputTokens, // totalTokens (computed)
			)

			// Prompt-cache attributes appear only when the response reports
			// cache activity.
			if tc.cacheRead > 0 {
				testutil.RequireAttribute(t, span, "gen_ai.usage.cache_read.input_tokens", tc.cacheRead)
			}
			if tc.cacheCreation > 0 {
				testutil.RequireAttribute(t, span, "gen_ai.usage.cache_creation.input_tokens", tc.cacheCreation)
			}
		})
	}

	t.Run("messages_with_retries", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		var attempts atomic.Int32
		server := startMockAnthropicServerWithFailures(t, 2, &attempts)

		f.Run("anthropicclient",
			fmt.Sprintf("-addr=%s", server.URL),
			"-api-key=test-key",
			"-model=claude-sonnet-4-5",
		)

		require.Equal(t, int32(3), attempts.Load(), "expected 2 failed attempts plus 1 success")
		span := f.RequireSingleSpan()
		testutil.RequireGenAIClientSemconv(
			t,
			span,
			"anthropic",
			"chat",
			"claude-sonnet-4-5",
			"local",
			server.Listener.Addr().String(),
			"msg-test-123",
			"claude-sonnet-4-5",
			[]string{"end_turn"},
			10,
			20,
			30,
		)
	})

	t.Run("count_tokens", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		server := startMockAnthropicServer(t, 0, 0)

		f.Run("anthropicclient",
			fmt.Sprintf("-addr=%s", server.URL),
			"-api-key=test-key",
			"-model=claude-sonnet-4-5",
			"-count-tokens",
		)

		span := f.RequireSingleSpan()
		require.Equal(t, "count_tokens claude-sonnet-4-5", span.Name())
		testutil.RequireAttribute(t, span, "gen_ai.system", "anthropic")
		testutil.RequireAttribute(t, span, "gen_ai.operation.name", "count_tokens")
		testutil.RequireAttribute(t, span, "gen_ai.request.model", "claude-sonnet-4-5")
		testutil.RequireAttribute(t, span, "gen_ai.provider.name", "local")
		testutil.RequireAttribute(t, span, "gen_ai.usage.input_tokens", int64(5))
		_, found := testutil.Attrs(span)["gen_ai.usage.output_tokens"]
		require.False(t, found, "count_tokens has no output tokens")
	})

	// otelc turns the SDK's own spans off for the process, so each streaming call
	// has to turn them back on to be traced, unless the user turned them off.
	for _, tc := range []struct {
		name      string
		args      []string
		sdkEnv    string
		wantSpans int
	}{
		{name: "streaming", args: []string{"-stream"}, wantSpans: 1},
		{name: "beta_streaming", args: []string{"-stream", "-beta"}, wantSpans: 1},
		{name: "streaming_disabled_by_user", args: []string{"-stream"}, sdkEnv: "false", wantSpans: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ver := testutil.AppModuleVersion(
				t,
				"anthropicclient",
				"github.com/anthropics/anthropic-sdk-go",
			); semver.Compare(ver, "v1.81.0") < 0 {
				t.Skipf("anthropic-sdk-go %s < v1.81.0 has no spans of its own", ver)
			}
			f := testutil.NewTestFixture(t)
			if tc.sdkEnv != "" {
				f.SetEnv("ANTHROPIC_OPEN_TELEMETRY", tc.sdkEnv)
			}
			server := startMockAnthropicServer(t, 0, 0)

			f.Run("anthropicclient", append([]string{
				fmt.Sprintf("-addr=%s", server.URL),
				"-api-key=test-key",
				"-model=claude-sonnet-4-5",
			}, tc.args...)...)

			spans := testutil.AllSpans(f.Traces())
			require.Len(t, spans, tc.wantSpans)
			for _, span := range spans {
				testutil.RequireAttribute(t, span, "gen_ai.request.model", "claude-sonnet-4-5")
				testutil.RequireAttribute(t, span, "gen_ai.response.id", "msg-test-123")
				testutil.RequireAttribute(t, span, "gen_ai.usage.output_tokens", int64(20))
			}
		})
	}

	t.Run("sdk_native_opentelemetry", func(t *testing.T) {
		if ver := testutil.AppModuleVersion(
			t,
			"anthropicclient",
			"github.com/anthropics/anthropic-sdk-go",
		); semver.Compare(
			ver,
			"v1.81.0",
		) < 0 {
			t.Skipf("anthropic-sdk-go %s < v1.81.0 does not support SDK-native OpenTelemetry", ver)
		}
		f := testutil.NewTestFixture(t)
		f.SetEnv("ANTHROPIC_OPEN_TELEMETRY", "true")
		server := startMockAnthropicServer(t, 0, 0)

		f.Run("anthropicclient",
			fmt.Sprintf("-addr=%s", server.URL),
			"-api-key=test-key",
			"-model=claude-sonnet-4-5",
		)

		spans := testutil.AllSpans(f.Traces())
		require.NotEmpty(t, spans)
		for _, s := range spans {
			require.False(t, testutil.HasAttribute("gen_ai.system", "anthropic")(s),
				"otelc anthropic span must not be emitted when ANTHROPIC_OPEN_TELEMETRY=true")
		}
	})
}

// anthropicStreamBody is a minimal Messages event stream; %q is the model.
const anthropicStreamBody = `event: message_start
data: {"type":"message_start","message":{"id":"msg-test-123","type":"message","role":"assistant","model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello!"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":20}}

event: message_stop
data: {"type":"message_stop"}

`

// startMockAnthropicServer creates a mock Anthropic API server for testing.
// Non-zero cache token values are included in the response usage to exercise
// the prompt-cache attribute path.
func startMockAnthropicServer(t *testing.T, cacheRead, cacheCreation int64) *httptest.Server {
	return startMockAnthropicServerInternal(t, cacheRead, cacheCreation, 0, nil)
}

func startMockAnthropicServerWithFailures(t *testing.T, failCount int32, attempts *atomic.Int32) *httptest.Server {
	return startMockAnthropicServerInternal(t, 0, 0, failCount, attempts)
}

func startMockAnthropicServerInternal(t *testing.T, cacheRead, cacheCreation int64, failCount int32, attempts *atomic.Int32) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("/v1/messages/count_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"input_tokens": 5}); err != nil {
			t.Errorf("failed to encode response: %v", err)
		}
	})
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		if attempts != nil && attempts.Add(1) <= failCount {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"transient failure"}}`))
			return
		}
		// Parse model from request body
		var reqBody struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if reqBody.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, anthropicStreamBody, reqBody.Model)
			return
		}

		usage := map[string]any{
			"input_tokens":  10,
			"output_tokens": 20,
		}
		if cacheRead > 0 {
			usage["cache_read_input_tokens"] = cacheRead
		}
		if cacheCreation > 0 {
			usage["cache_creation_input_tokens"] = cacheCreation
		}

		w.Header().Set("Content-Type", "application/json")
		resp := map[string]any{
			"id":    "msg-test-123",
			"type":  "message",
			"role":  "assistant",
			"model": reqBody.Model,
			"content": []map[string]any{
				{
					"type": "text",
					"text": "Hello!",
				},
			},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         usage,
		}
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("failed to encode response: %v", err)
		}
	})

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}
