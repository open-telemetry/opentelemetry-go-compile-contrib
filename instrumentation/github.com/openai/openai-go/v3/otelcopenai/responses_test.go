// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v3

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

type responsesTransport func(*http.Request) (*http.Response, error)

func (f responsesTransport) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestResponsesTelemetry(t *testing.T) {
	const (
		requestModel = "gpt-4.1"
		response     = `{"id":"resp_123","object":"response","model":"gpt-4.1-2025-04-14","status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15,"input_tokens_details":{"cached_tokens":4}},"output":[{"type":"message","content":[{"type":"output_text","text":"Hello there"}]}]}`
	)
	for _, tc := range []struct {
		name    string
		stream  bool
		capture bool
	}{
		{name: "json"},
		{name: "json_with_capture", capture: true},
		{name: "sse", stream: true},
		{name: "sse_with_capture", stream: true, capture: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := setupTestMeter(t)
			recorder := setupTestTracer(t)
			payload, contentType := response, "application/json"
			if tc.stream {
				contentType = "text/event-stream; charset=utf-8"
				payload = "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_123\"}}\n\n" +
					"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"Hello\"}\n\n" +
					"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\" there\"}\n\n" +
					"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
			}
			client := openai.NewClient(
				option.WithAPIKey("test-key"),
				option.WithBaseURL("https://api.openai.com/v1"),
				option.WithMiddleware(otelMiddleware(func() bool { return tc.capture })),
				option.WithHTTPClient(responsesTransport(func(req *http.Request) (*http.Response, error) {
					require.Equal(t, http.MethodPost, req.Method)
					require.Equal(t, "/v1/responses", req.URL.Path)
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.Contains(t, string(body), "Say hello")
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{contentType}},
						Body:       io.NopCloser(strings.NewReader(payload)),
					}, nil
				})),
			)
			params := responses.ResponseNewParams{
				Model:           requestModel,
				Input:           responses.ResponseNewParamsInputUnion{OfString: openai.String("Say hello")},
				MaxOutputTokens: openai.Int(42),
			}
			if tc.stream {
				stream := client.Responses.NewStreaming(t.Context(), params)
				require.Empty(t, recorder.Ended(), "span must stay open during streaming")
				var events []string
				for stream.Next() {
					events = append(events, stream.Current().Type)
				}
				require.NoError(t, stream.Err())
				require.NoError(t, stream.Close())
				require.Equal(
					t,
					[]string{
						"response.created",
						"response.output_text.delta",
						"response.output_text.delta",
						"response.completed",
					},
					events,
				)
			} else {
				result, err := client.Responses.New(t.Context(), params)
				require.NoError(t, err)
				require.Equal(t, "Hello there", result.OutputText())
			}

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			assert.Equal(t, "chat "+requestModel, span.Name())
			assert.Equal(t, codes.Unset, span.Status().Code)
			attrs := span.Attributes()
			assertAttribute(t, attrs, "gen_ai.operation.name", "chat")
			assertAttribute(t, attrs, "gen_ai.response.id", "resp_123")
			assertAttribute(t, attrs, "gen_ai.response.model", "gpt-4.1-2025-04-14")
			assertSliceAttribute(t, attrs, "gen_ai.response.finish_reasons", []string{"stop"})
			assertInt64Attribute(t, attrs, "gen_ai.request.max_tokens", 42)
			assertInt64Attribute(t, attrs, "gen_ai.usage.input_tokens", 12)
			assertInt64Attribute(t, attrs, "gen_ai.usage.output_tokens", 3)
			assertInt64Attribute(t, attrs, "gen_ai.usage.total_tokens", 15)
			assertInt64Attribute(t, attrs, "gen_ai.usage.cache_read.input_tokens", 4)
			if tc.stream {
				assertAttribute(t, attrs, "gen_ai.request.is_stream", "true")
				set := attribute.NewSet(attrs...)
				_, hasFirstToken := set.Value(attribute.Key("gen_ai.response.time_to_first_token"))
				assert.True(t, hasFirstToken)
			}
			if tc.capture {
				events := span.Events()
				require.Len(t, events, 2)
				assert.Equal(t, "gen_ai.content.prompt", events[0].Name)
				assertAttribute(t, events[0].Attributes, "gen_ai.prompt", "Say hello")
				assert.Equal(t, "gen_ai.content.completion", events[1].Name)
				assertAttribute(t, events[1].Attributes, "gen_ai.completion", "Hello there")
			} else {
				assert.Empty(t, span.Events())
			}
			points := durationDataPoints(t, reader)
			require.Len(t, points, 1)
			assert.EqualValues(t, 1, points[0].Count)
			_, hasError := points[0].Attributes.Value(attribute.Key("error.type"))
			assert.False(t, hasError)
		})
	}
}

func TestResponsesOutcomes(t *testing.T) {
	const toolResponse = `{"status":"completed","output":[{"type":"reasoning","summary":[]},{"type":"function_call","name":"get_weather","arguments":"{}"}]}`

	for _, tc := range []struct {
		name       string
		stream     bool
		body       string
		wantError  string
		wantReason string
	}{
		{name: "json_function_call", body: toolResponse, wantReason: "tool_calls"},
		{name: "stream_function_call", stream: true, body: `data: {"type":"response.completed","response":` + toolResponse + "}\n\n", wantReason: "tool_calls"},
		{name: "json_failure", body: `{"status":"failed","error":{"message":"private error details"}}`, wantError: "response.failed"},
		{name: "stream_failure", stream: true, body: "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"private error details\"}}}\n\n", wantError: "response.failed"},
		{name: "stream_error", stream: true, body: "data: {\"type\":\"error\",\"message\":\"private error details\"}\n\n", wantError: "error"},
		{name: "stream_incomplete", stream: true, body: "data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n", wantReason: "length"},
		{name: "stream_ended_early", stream: true, body: "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_123\"}}\n\n", wantError: "stream_aborted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := setupTestMeter(t)
			recorder := setupTestTracer(t)
			req, err := http.NewRequestWithContext(
				t.Context(),
				http.MethodPost,
				"https://api.openai.com/v1/responses",
				strings.NewReader(`{"prompt":{"id":"pmpt_123"}}`),
			)
			require.NoError(t, err)

			contentType := "application/json"
			if tc.stream {
				contentType = "text/event-stream"
			}
			resp, err := OtelMiddleware()(req, func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{contentType}},
					Body:       io.NopCloser(strings.NewReader(tc.body)),
				}, nil
			})
			require.NoError(t, err)
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tc.body, string(body))

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			assert.Equal(t, "chat", span.Name())
			assertNoAttribute(t, span.Attributes(), "gen_ai.usage.input_tokens")
			assertNoAttribute(t, span.Attributes(), "gen_ai.response.time_to_first_token")
			assert.NotContains(t, span.Status().Description, "private")
			points := durationDataPoints(t, reader)
			require.Len(t, points, 1)
			errorType, hasError := points[0].Attributes.Value(attribute.Key("error.type"))
			if tc.wantError != "" {
				assert.Equal(t, codes.Error, span.Status().Code)
				assertAttribute(t, span.Attributes(), "error.type", tc.wantError)
				assert.True(t, hasError)
				assert.Equal(t, tc.wantError, errorType.AsString())
			} else {
				assert.Equal(t, codes.Unset, span.Status().Code)
				assert.False(t, hasError)
			}
			if tc.wantReason != "" {
				assertSliceAttribute(t, span.Attributes(), "gen_ai.response.finish_reasons", []string{tc.wantReason})
			} else {
				assertNoAttribute(t, span.Attributes(), "gen_ai.response.finish_reasons")
			}
		})
	}
}
