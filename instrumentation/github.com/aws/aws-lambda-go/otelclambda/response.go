// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/trace"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

const (
	minHTTPStatus = 100
	maxHTTPStatus = 599
)

// httpIntegrationContentType marks a streamed HTTP response, such as
// events.LambdaFunctionURLStreamingResponse.
const httpIntegrationContentType = "application/vnd.awslambda.http-integration-response"

type contentTyper interface {
	ContentType() string
}

// sentLater reports whether the handler hands over a response that is still
// being produced, so the invocation only ends once the Runtime API client
// has read it. In-memory readers are complete when the handler returns, and
// the HTTP client of older aws-lambda-go releases derives the Content-Length
// from their concrete type, so they are not replaced.
func sentLater(response io.Reader) bool {
	switch response.(type) {
	case nil, *bytes.Reader, *strings.Reader, interface{ Bytes() []byte }:
		return false
	default:
		return true
	}
}

// newSentResponse wraps response so that the invocation span ends when
// handleInvoke closes it, which it does after posting the response in every
// supported aws-lambda-go release. The wrapper has a ContentType method only
// when response has one, because handleInvoke falls back to its own default
// content type otherwise.
func newSentResponse(inv *invocation, response io.Reader) io.Reader {
	sent := &sentResponse{Reader: response, inv: inv}
	if typed, ok := response.(contentTyper); ok {
		return typedSentResponse{sentResponse: sent, contentTyper: typed}
	}
	return sent
}

type sentResponse struct {
	io.Reader

	inv  *invocation
	once sync.Once
}

func (r *sentResponse) Close() error {
	var err error
	if closer, ok := r.Reader.(io.Closer); ok {
		err = closer.Close()
	}
	r.once.Do(func() {
		// Read after the response is sent: a streamed response may only fix
		// its status code when it is first read.
		if r.inv.isHTTP {
			recordHTTPResponse(r.inv.span, r.Reader)
		}
		r.inv.span.End()
	})
	return err
}

type typedSentResponse struct {
	*sentResponse
	contentTyper
}

// streamedStatusCode reads the StatusCode field of a streamed HTTP response.
// The field is matched by name because the aws-lambda-go releases before the
// streaming response type are still supported.
func streamedStatusCode(response io.Reader) (int, bool) {
	typed, ok := response.(contentTyper)
	if !ok || typed.ContentType() != httpIntegrationContentType {
		return 0, false
	}
	value := reflect.ValueOf(response)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return 0, false
	}
	field := value.Elem().FieldByName("StatusCode")
	if !field.IsValid() || !field.CanInt() {
		return 0, false
	}
	return int(field.Int()), true
}

// recordHTTPResponse records the status code of a proxy response. 5xx fails
// the span, as for any HTTP server span.
func recordHTTPResponse(span trace.Span, response io.Reader) {
	status, ok := responseStatusCode(response)
	if !ok {
		return
	}
	span.SetAttributes(httpsemconv.HTTPServerResponseTraceAttrs(status, 0)...)
	span.SetStatus(httpsemconv.HTTPServerStatus(status))
}

// responseStatusCode reads the status code of a buffered proxy response or of
// a streamed HTTP response without consuming either: the bytes belong to the
// Runtime API client.
func responseStatusCode(response io.Reader) (int, bool) {
	status, ok := streamedStatusCode(response)
	if !ok {
		buffered, isBuffered := response.(interface{ Bytes() []byte })
		if !isBuffered {
			return 0, false
		}
		var proxyResponse struct {
			StatusCode int `json:"statusCode"`
		}
		if err := json.Unmarshal(buffered.Bytes(), &proxyResponse); err != nil {
			return 0, false
		}
		status = proxyResponse.StatusCode
	}
	if status < minHTTPStatus || status > maxHTTPStatus {
		return 0, false
	}
	return status, true
}
