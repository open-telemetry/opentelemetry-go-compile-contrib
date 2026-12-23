// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package v2

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/openai/openai-go/v2"
	"github.com/openai/openai-go/v2/option"
	"github.com/openai/openai-go/v2/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type responsesTransport func(*http.Request) (*http.Response, error)

func (f responsesTransport) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestResponsesTelemetry(t *testing.T) {
	const response = `{"id":"resp_123","object":"response","model":"gpt-4.1","status":"completed","usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15}}`
	for _, mode := range []string{"json", "sse"} {
		t.Run(mode, func(t *testing.T) {
			recorder := setupTestTracer(t)
			client := openai.NewClient(
				option.WithAPIKey("test-key"),
				option.WithBaseURL("https://api.openai.com/v1"),
				option.WithMiddleware(OtelMiddleware()),
				option.WithHTTPClient(responsesTransport(func(req *http.Request) (*http.Response, error) {
					require.Equal(t, "/v1/responses", req.URL.Path)
					body, contentType := response, "application/json"
					if mode == "sse" {
						body = "data: {\"type\":\"response.completed\",\"response\":" + response + "}\n\n"
						contentType = "text/event-stream"
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{contentType}},
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				})),
			)
			params := responses.ResponseNewParams{
				Model: "gpt-4.1",
				Input: responses.ResponseNewParamsInputUnion{OfString: openai.String("Hello")},
			}
			if mode == "sse" {
				stream := client.Responses.NewStreaming(t.Context(), params)
				require.True(t, stream.Next())
				require.Equal(t, "response.completed", stream.Current().Type)
				require.False(t, stream.Next())
				require.NoError(t, stream.Err())
				require.NoError(t, stream.Close())
			} else {
				result, err := client.Responses.New(t.Context(), params)
				require.NoError(t, err)
				require.Equal(t, "resp_123", result.ID)
			}

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			assert.Equal(t, "chat gpt-4.1", spans[0].Name())
			assertAttribute(t, spans[0].Attributes(), "gen_ai.response.id", "resp_123")
			assertInt64Attribute(t, spans[0].Attributes(), "gen_ai.usage.input_tokens", 12)
		})
	}
}
