// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package streaming

import (
	"encoding/json"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc-contrib/pkg/otelcconv"
)

const (
	responsesFailed   = "response.failed"
	responsesError    = "error"
	responseTextDelta = "response.output_text.delta"
)

// ParseResponsesRequest extracts request attributes and optionally captures text input.
func ParseResponsesRequest(body []byte, captureContent bool) (string, []attribute.KeyValue, []string, error) {
	var req struct {
		Model           string   `json:"model"`
		MaxOutputTokens *int64   `json:"max_output_tokens"`
		Temperature     *float64 `json:"temperature"`
		TopP            *float64 `json:"top_p"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return "", nil, nil, err
	}

	var attrs []attribute.KeyValue
	if req.MaxOutputTokens != nil {
		attrs = append(attrs, otelsemconv.GenAIRequestMaxTokensKey.Int64(*req.MaxOutputTokens))
	}
	if req.Temperature != nil {
		attrs = append(attrs, otelsemconv.GenAIRequestTemperature(*req.Temperature))
	}
	if req.TopP != nil {
		attrs = append(attrs, otelsemconv.GenAIRequestTopP(*req.TopP))
	}
	if !captureContent {
		return req.Model, attrs, nil, nil
	}

	var input struct {
		Input json.RawMessage `json:"input"`
	}
	var prompts []string
	if json.Unmarshal(body, &input) == nil {
		var text string
		if json.Unmarshal(input.Input, &text) == nil {
			prompts = []string{text}
		} else {
			prompts = responseMessageText(input.Input, "input_text")
		}
	}
	return req.Model, attrs, prompts, nil
}

type responseMetadata struct {
	ID     string `json:"id"`
	Model  string `json:"model"`
	Status string `json:"status"`
	Output []struct {
		Type string `json:"type"`
	} `json:"output"`
	IncompleteDetails struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Usage *struct {
		InputTokens        int64           `json:"input_tokens"`
		OutputTokens       int64           `json:"output_tokens"`
		TotalTokens        int64           `json:"total_tokens"`
		InputTokensDetails json.RawMessage `json:"input_tokens_details"`
	} `json:"usage"`
}

func (r *responseMetadata) setSpanAttributes(span trace.Span) {
	if r.ID != "" {
		span.SetAttributes(otelsemconv.GenAIResponseID(r.ID))
	}
	if r.Model != "" {
		span.SetAttributes(otelsemconv.GenAIResponseModel(r.Model))
	}
	if r.Usage != nil {
		span.SetAttributes(
			otelsemconv.GenAIUsageInputTokensKey.Int64(r.Usage.InputTokens),
			otelsemconv.GenAIUsageOutputTokensKey.Int64(r.Usage.OutputTokens),
			otelcconv.GenAIUsageTotalTokensKey.Int64(r.Usage.TotalTokens),
		)
		if cached := cachedPromptTokens(r.Usage.InputTokensDetails); cached > 0 {
			span.SetAttributes(otelcconv.GenAIUsageCacheReadInputTokensKey.Int64(cached))
		}
	}

	if reason := r.finishReason(); reason != "" {
		span.SetAttributes(otelsemconv.GenAIResponseFinishReasonsKey.StringSlice([]string{reason}))
	}
}

func (r *responseMetadata) finishReason() string {
	if r.Status == "completed" {
		for _, item := range r.Output {
			if item.Type == "function_call" {
				return "tool_calls"
			}
		}
		return "stop"
	}
	switch r.IncompleteDetails.Reason {
	case "max_output_tokens":
		return "length"
	case "content_filter":
		return "content_filter"
	}
	return ""
}

// RecordResponsesResponse records metadata and optionally text for a JSON response.
// It returns the error attribute for the duration metric when the response failed.
func RecordResponsesResponse(body []byte, span trace.Span, captureContent bool) attribute.KeyValue {
	var response responseMetadata
	if json.Unmarshal(body, &response) != nil {
		return attribute.KeyValue{}
	}
	response.setSpanAttributes(span)
	if response.Status == "failed" {
		errorType := otelsemconv.ErrorTypeKey.String(responsesFailed)
		span.SetStatus(codes.Error, responsesFailed)
		span.SetAttributes(errorType)
		return errorType
	}
	if captureContent {
		var output struct {
			Output json.RawMessage `json:"output"`
		}
		if json.Unmarshal(body, &output) == nil {
			for _, text := range responseMessageText(output.Output, "output_text") {
				span.AddEvent("gen_ai.content.completion", trace.WithAttributes(
					attribute.String("gen_ai.completion", TruncateContent(text)),
				))
			}
		}
	}
	return attribute.KeyValue{}
}

func responseMessageText(body json.RawMessage, textType string) []string {
	var messages []struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(body, &messages) != nil {
		return nil
	}

	var texts []string
	for _, message := range messages {
		if message.Type != "" && message.Type != "message" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) == nil {
			if text != "" {
				texts = append(texts, text)
			}
			continue
		}

		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(message.Content, &parts) != nil {
			continue
		}
		combined := contentAccumulator{limit: ContentCaptureLimit}
		for _, part := range parts {
			if part.Type == textType {
				combined.Append(part.Text)
			}
		}
		if combined.String() != "" {
			texts = append(texts, combined.String())
		}
	}
	return texts
}

func (r *StreamingReader) processResponsesChunk(payload []byte) {
	var event struct {
		Type        string            `json:"type"`
		Response    *responseMetadata `json:"response"`
		OutputIndex int               `json:"output_index"`
		Delta       string            `json:"delta"`
	}
	if json.Unmarshal(payload, &event) != nil {
		return
	}

	// A later Responses event shows the stream continued past the skipped line.
	if strings.HasPrefix(event.Type, "response.") {
		r.skippedResponsesLine = false
	}

	switch event.Type {
	case "response.created", "response.completed", "response.incomplete", responsesFailed:
		if event.Response != nil {
			event.Response.setSpanAttributes(r.span)
		}
		if event.Type != "response.created" {
			r.completed = true
		}
		if event.Type == responsesFailed {
			r.responseError = responsesFailed
		}
	case responsesError:
		r.completed = true
		r.responseError = responsesError
	case responseTextDelta, "response.function_call_arguments.delta":
		if event.Delta == "" {
			return
		}
		if r.first.IsZero() {
			r.first = time.Now()
		}
		if r.captureContent && event.Type == responseTextDelta {
			r.captureChunkContent(event.OutputIndex, event.Delta)
		}
	}
}
