// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/pkg/otelcconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

type requestConfigAccessors struct {
	request           func(any) *http.Request
	setRequestContext func(any, context.Context)
	effectiveURL      func(any) *url.URL
	body              func(any) io.Reader
	setBody           func(any, io.Reader)
	responseBodyInto  func(any) any
}

var rcAccessors requestConfigAccessors //nolint:gochecknoglobals // populated via linkname from requestconfig init

// setRequestConfigRequestAccessors is called from requestconfig's init via go:linkname.
func setRequestConfigRequestAccessors(
	request func(any) *http.Request,
	setRequestContext func(any, context.Context),
	effectiveURL func(any) *url.URL,
) {
	rcAccessors.request = request
	rcAccessors.setRequestContext = setRequestContext
	rcAccessors.effectiveURL = effectiveURL
}

// setRequestConfigBodyAccessors is called from requestconfig's init via go:linkname.
func setRequestConfigBodyAccessors(
	body func(any) io.Reader,
	setBody func(any, io.Reader),
	responseBodyInto func(any) any,
) {
	rcAccessors.body = body
	rcAccessors.setBody = setBody
	rcAccessors.responseBodyInto = responseBodyInto
}

type executeState struct {
	recv      any
	ctx       context.Context
	span      trace.Span
	op        operationType
	start     time.Time
	baseAttrs []attribute.KeyValue
}

// BeforeExecute starts a single client span and duration timer for
// (*RequestConfig).Execute so automatic SDK retries are covered by one logical
// operation rather than one span per HTTP attempt.
func BeforeExecute(ictx hook.HookContext, recv any) {
	if !enabler.Enable() || !runtime.Ready() || sdkNativeTracingActive() {
		return
	}
	if rcAccessors.request == nil {
		return
	}
	initInstrumentation()

	req := rcAccessors.request(recv)
	body := rcAccessors.body(recv)
	if req == nil || req.URL == nil || body == nil {
		return
	}

	op := classifyOperation(req.URL.Path)
	if op == opUnknown {
		return
	}

	bodyBytes, err := readBoundedRequestBody(body, func(r io.Reader) {
		rcAccessors.setBody(recv, r)
	})
	if err != nil {
		return
	}

	model, isStream, reqAttrs := parseMessagesRequest(bodyBytes)
	if model == "" || isStream {
		return
	}

	targetURL := rcAccessors.effectiveURL(recv)
	if targetURL == nil {
		targetURL = req.URL
	}
	built := buildSpanAttributes(op, model, targetURL, reqAttrs)

	start := time.Now()
	//nolint:spancheck // span ownership transfers to AfterExecute via ictx.SetData
	ctx, span := tracer.Start(req.Context(), built.spanName,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(built.spanAttrs...),
	)
	ctx = runtime.SuppressHTTPClientInstrumentation(ctx)
	rcAccessors.setRequestContext(recv, ctx)

	ictx.SetData(executeState{
		recv:      recv,
		ctx:       ctx,
		span:      span,
		op:        op,
		start:     start,
		baseAttrs: built.baseAttrs,
	})
} //nolint:spancheck // span ownership transfers to AfterExecute via ictx.SetData

// AfterExecute completes the span and records gen_ai.client.operation.duration
// when (*RequestConfig).Execute returns.
func AfterExecute(ictx hook.HookContext, err error) {
	state, ok := ictx.GetData().(executeState)
	if !ok || state.span == nil {
		return
	}

	var errorAttrs []attribute.KeyValue
	defer func() {
		if operationDuration != nil {
			attrs := append(append([]attribute.KeyValue(nil), state.baseAttrs...), errorAttrs...)
			operationDuration.Record(state.ctx, time.Since(state.start).Seconds(),
				metric.WithAttributes(attrs...))
		}
	}()

	if err != nil {
		errorTypeAttr := otelsemconv.ErrorType(err)
		var apiErr *sdk.Error
		if errors.As(err, &apiErr) && apiErr.StatusCode > 0 {
			errorTypeAttr = otelsemconv.ErrorTypeKey.String(strconv.Itoa(apiErr.StatusCode))
		}
		state.span.RecordError(err)
		state.span.SetStatus(codes.Error, err.Error())
		state.span.SetAttributes(errorTypeAttr)
		state.span.End()
		errorAttrs = []attribute.KeyValue{errorTypeAttr}
		return
	}

	if rcAccessors.responseBodyInto != nil {
		recordDecodedResponse(rcAccessors.responseBodyInto(state.recv), state.span, state.op)
	}
	state.span.End()
}

// readBoundedRequestBody reads up to maxRequestBodySize bytes from body without
// consuming it or breaking *bytes.Buffer / *bytes.Reader seekability for retries.
func readBoundedRequestBody(body io.Reader, setBody func(io.Reader)) ([]byte, error) {
	switch b := body.(type) {
	case *bytes.Buffer:
		raw := b.Bytes()
		if len(raw) > maxRequestBodySize {
			raw = raw[:maxRequestBodySize]
		}
		return raw, nil
	case *bytes.Reader:
		raw, err := io.ReadAll(io.LimitReader(b, maxRequestBodySize))
		_, _ = b.Seek(0, io.SeekStart)
		return raw, err
	default:
		var buf bytes.Buffer
		tee := io.TeeReader(body, &buf)
		raw, err := io.ReadAll(io.LimitReader(tee, maxRequestBodySize))
		if rc, ok := body.(io.ReadCloser); ok {
			setBody(struct {
				io.Reader
				io.Closer
			}{io.MultiReader(&buf, body), rc})
		} else {
			setBody(io.MultiReader(&buf, body))
		}
		return raw, err
	}
}

func recordDecodedResponse(dst any, span trace.Span, op operationType) {
	if dst == nil {
		return
	}
	if op == opCountTokens {
		if tc, ok := dst.(*sdk.MessageTokensCount); ok && tc != nil {
			span.SetAttributes(otelsemconv.GenAIUsageInputTokensKey.Int64(tc.InputTokens))
			return
		}
		if raw, err := json.Marshal(dst); err == nil {
			parseCountTokensResponse(raw, span)
		}
		return
	}

	if msg, ok := dst.(*sdk.Message); ok && msg != nil {
		var reasons []string
		if msg.StopReason != "" {
			reasons = append(reasons, string(msg.StopReason))
		}
		setMessageResponseAttributes(span, messageResponseAttrs{
			id:                  msg.ID,
			model:               msg.Model,
			reasons:             reasons,
			inputTokens:         msg.Usage.InputTokens,
			outputTokens:        msg.Usage.OutputTokens,
			cacheReadTokens:     msg.Usage.CacheReadInputTokens,
			cacheCreationTokens: msg.Usage.CacheCreationInputTokens,
		})
		return
	}

	if raw, err := json.Marshal(dst); err == nil {
		parseMessagesResponse(raw, span)
	}
}

type messageResponseAttrs struct {
	id                  string
	model               string
	reasons             []string
	inputTokens         int64
	outputTokens        int64
	cacheReadTokens     int64
	cacheCreationTokens int64
}

func setMessageResponseAttributes(span trace.Span, attrs messageResponseAttrs) {
	totalInput := attrs.inputTokens + attrs.cacheReadTokens + attrs.cacheCreationTokens
	span.SetAttributes(
		otelsemconv.GenAIResponseID(attrs.id),
		otelsemconv.GenAIResponseModel(attrs.model),
		otelsemconv.GenAIResponseFinishReasonsKey.StringSlice(attrs.reasons),
		otelsemconv.GenAIUsageInputTokensKey.Int64(totalInput),
		otelsemconv.GenAIUsageOutputTokensKey.Int64(attrs.outputTokens),
		otelcconv.GenAIUsageTotalTokensKey.Int64(totalInput+attrs.outputTokens),
	)
	if attrs.cacheReadTokens > 0 {
		span.SetAttributes(otelcconv.GenAIUsageCacheReadInputTokensKey.Int64(attrs.cacheReadTokens))
	}
	if attrs.cacheCreationTokens > 0 {
		span.SetAttributes(otelcconv.GenAIUsageCacheCreationInputTokensKey.Int64(attrs.cacheCreationTokens))
	}
}
