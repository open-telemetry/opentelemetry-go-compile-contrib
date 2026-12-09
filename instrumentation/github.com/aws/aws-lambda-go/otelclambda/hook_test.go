// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/lambda/messages"
	"github.com/aws/aws-lambda-go/lambdacontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	testFunctionName = "orders"
	testRequestID    = "8476a536-e9f4-11e8-9739-2dfe598c3fcd"
	testAliasARN     = "arn:aws:lambda:eu-west-1:123456789012:function:orders:live"

	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	testSpanID      = "00f067aa0ba902b7"
	testTraceparent = "00-" + testTraceID + "-" + testSpanID + "-01"

	testXRayHeader  = "Root=1-5759e988-bd862e3fe1be46a994272793;Parent=53995c3f42cd8ad8;Sampled=1"
	testXRayTraceID = "5759e988bd862e3fe1be46a994272793"
	testXRaySpanID  = "53995c3f42cd8ad8"
)

// logRecorder keeps the log records the SDK hands to its processors.
type logRecorder struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (r *logRecorder) OnEmit(_ context.Context, record *sdklog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record.Clone())
	return nil
}

func (*logRecorder) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (*logRecorder) Shutdown(context.Context) error                         { return nil }
func (*logRecorder) ForceFlush(context.Context) error                       { return nil }

func (r *logRecorder) all() []sdklog.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]sdklog.Record(nil), r.records...)
}

// setup installs recording providers and resets the state that the hooks keep
// for the lifetime of a process. It pins every environment variable the hooks
// read, so that the shell running the tests cannot change their outcome.
func setup(t *testing.T) (*tracetest.SpanRecorder, *logRecorder) {
	t.Helper()
	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "aws_lambda")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", testFunctionName)
	t.Setenv("AWS_LAMBDA_FUNCTION_VERSION", "3")
	t.Setenv("AWS_LAMBDA_INITIALIZATION_TYPE", "")

	spans := tracetest.NewSpanRecorder()
	// The SDK reads OTEL_TRACES_SAMPLER unless a sampler is given.
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSpanProcessor(spans))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	logs := &logRecorder{}
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(logs))
	otel.SetLoggerProvider(lp)
	t.Cleanup(func() { _ = lp.Shutdown(context.Background()) })

	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{},
	))

	initOnce = sync.Once{}
	invoked.Store(false)
	t.Cleanup(func() {
		initOnce = sync.Once{}
		invoked.Store(false)
	})
	return spans, logs
}

// invocationContext returns a context like the one handleInvoke gives to
// callBytesHandlerFunc, without the X-Ray trace header.
func invocationContext() context.Context {
	return lambdacontext.NewContext(context.Background(), &lambdacontext.LambdaContext{
		AwsRequestID:       testRequestID,
		InvokedFunctionArn: testAliasARN,
	})
}

// invoke runs both hooks around a handler outcome and returns the context the
// handler would have received.
func invoke(
	ctx context.Context,
	payload string,
	response *bytes.Buffer,
	invokeErr *messages.InvokeResponse_Error,
) context.Context {
	ictx := hooktest.NewMockHookContext(ctx, []byte(payload), nil)
	BeforeCallBytesHandlerFunc(ictx, ctx, []byte(payload), nil)
	handlerCtx, _ := ictx.GetParam(contextParamIndex).(context.Context)
	if response == nil {
		AfterCallBytesHandlerFunc(ictx, nil, invokeErr)
	} else {
		AfterCallBytesHandlerFunc(ictx, response, invokeErr)
	}
	return handlerCtx
}

func attrMap(attrs []attribute.KeyValue) map[attribute.Key]attribute.Value {
	m := make(map[attribute.Key]attribute.Value, len(attrs))
	for _, attr := range attrs {
		m[attr.Key] = attr.Value
	}
	return m
}

func requireSingleSpan(t *testing.T, spans *tracetest.SpanRecorder) sdktrace.ReadOnlySpan {
	t.Helper()
	ended := spans.Ended()
	require.Len(t, ended, 1)
	return ended[0]
}

func TestInvocationSpan(t *testing.T) {
	spans, logs := setup(t)

	ctx := invocationContext()
	handlerCtx := invoke(ctx, `{"Records":[]}`, bytes.NewBufferString(`"done"`), nil)

	span := requireSingleSpan(t, spans)
	assert.Equal(t, testFunctionName, span.Name())
	assert.Equal(t, trace.SpanKindServer, span.SpanKind())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.False(t, span.Parent().IsValid())
	assert.Equal(t, instrumentationName, span.InstrumentationScope().Name)

	attrs := attrMap(span.Attributes())
	assert.Equal(t, "other", attrs["faas.trigger"].AsString())
	assert.Equal(t, testRequestID, attrs["faas.invocation_id"].AsString())
	assert.True(t, attrs["faas.coldstart"].AsBool())
	assert.Equal(t, testAliasARN, attrs["aws.lambda.invoked_arn"].AsString())
	assert.Equal(t, "arn:aws:lambda:eu-west-1:123456789012:function:orders:3", attrs["cloud.resource_id"].AsString())
	assert.Equal(t, "123456789012", attrs["cloud.account.id"].AsString())
	assert.NotContains(t, attrs, attribute.Key("http.request.method"))

	require.NotNil(t, handlerCtx)
	assert.Equal(t, span.SpanContext(), trace.SpanContextFromContext(handlerCtx))
	// The handler context keeps what aws-lambda-go put into it.
	lc, ok := lambdacontext.FromContext(handlerCtx)
	require.True(t, ok)
	assert.Equal(t, testRequestID, lc.AwsRequestID)

	assert.Empty(t, logs.all())
}

func TestColdStart(t *testing.T) {
	t.Run("only the first invocation is a cold start", func(t *testing.T) {
		spans, _ := setup(t)

		invoke(invocationContext(), `{}`, nil, nil)
		invoke(invocationContext(), `{}`, nil, nil)

		ended := spans.Ended()
		require.Len(t, ended, 2)
		assert.True(t, attrMap(ended[0].Attributes())["faas.coldstart"].AsBool())
		assert.False(t, attrMap(ended[1].Attributes())["faas.coldstart"].AsBool())
	})

	t.Run("provisioned concurrency has no cold start", func(t *testing.T) {
		spans, _ := setup(t)
		t.Setenv("AWS_LAMBDA_INITIALIZATION_TYPE", "provisioned-concurrency")

		invoke(invocationContext(), `{}`, nil, nil)

		span := requireSingleSpan(t, spans)
		assert.False(t, attrMap(span.Attributes())["faas.coldstart"].AsBool())
	})
}

func TestSpanName(t *testing.T) {
	tests := []struct {
		name         string
		functionName string
		payload      string
		want         string
	}{
		{
			name:         "function name",
			functionName: testFunctionName,
			payload:      `{}`,
			want:         testFunctionName,
		},
		{
			name:         "route of an API Gateway event",
			functionName: testFunctionName,
			payload:      `{"resource":"/pets/{id}","httpMethod":"GET","requestContext":{}}`,
			want:         "/pets/{id}",
		},
		{
			name:         "function name for the default route",
			functionName: testFunctionName,
			payload:      `{"version":"2.0","routeKey":"$default","requestContext":{"http":{"method":"GET"}}}`,
			want:         testFunctionName,
		},
		{
			name:    "function name from the invoked ARN",
			payload: `{}`,
			want:    "orders",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spans, _ := setup(t)
			t.Setenv("AWS_LAMBDA_FUNCTION_NAME", tt.functionName)

			invoke(invocationContext(), tt.payload, nil, nil)

			assert.Equal(t, tt.want, requireSingleSpan(t, spans).Name())
		})
	}
}

func TestSpanNameWithoutFunctionName(t *testing.T) {
	spans, _ := setup(t)
	t.Setenv("AWS_LAMBDA_FUNCTION_NAME", "")

	// No Lambda context either, as when the hook runs outside of Lambda.
	invoke(context.Background(), `{}`, nil, nil)

	span := requireSingleSpan(t, spans)
	assert.Equal(t, "lambda", span.Name())
	assert.NotContains(t, attrMap(span.Attributes()), attribute.Key("faas.invocation_id"))
}

func TestHTTPEventSpan(t *testing.T) {
	spans, _ := setup(t)

	payload := `{
		"resource": "/pets/{id}",
		"path": "/pets/7",
		"httpMethod": "GET",
		"headers": {"traceparent": "` + testTraceparent + `", "baggage": "tenant=acme"},
		"requestContext": {"protocol": "HTTP/1.1"}
	}`
	handlerCtx := invoke(invocationContext(), payload, bytes.NewBufferString(`{"statusCode":404,"body":""}`), nil)

	span := requireSingleSpan(t, spans)
	assert.Equal(t, "/pets/{id}", span.Name())
	assert.Equal(t, testTraceID, span.SpanContext().TraceID().String())
	assert.Equal(t, testSpanID, span.Parent().SpanID().String())
	assert.True(t, span.Parent().IsRemote())
	// A client error is not an error of the server.
	assert.Equal(t, codes.Unset, span.Status().Code)

	attrs := attrMap(span.Attributes())
	assert.Equal(t, "http", attrs["faas.trigger"].AsString())
	assert.Equal(t, "/pets/{id}", attrs["http.route"].AsString())
	assert.Equal(t, int64(404), attrs["http.response.status_code"].AsInt64())
	assert.NotContains(t, attrs, attribute.Key("error.type"))

	assert.Equal(t, "acme", baggage.FromContext(handlerCtx).Member("tenant").Value())
}

func TestHTTPResponseStatus(t *testing.T) {
	const payload = `{"resource":"/pets","httpMethod":"GET","requestContext":{}}`

	t.Run("server error fails the span", func(t *testing.T) {
		spans, _ := setup(t)

		invoke(invocationContext(), payload, bytes.NewBufferString(`{"statusCode":503}`), nil)

		span := requireSingleSpan(t, spans)
		assert.Equal(t, codes.Error, span.Status().Code)
		attrs := attrMap(span.Attributes())
		assert.Equal(t, int64(503), attrs["http.response.status_code"].AsInt64())
		assert.Equal(t, "503", attrs["error.type"].AsString())
	})

	t.Run("response without a status code", func(t *testing.T) {
		for _, response := range []string{`"plain"`, `{"statusCode":"200"}`, `{"statusCode":7}`, `not json`} {
			spans, _ := setup(t)

			invoke(invocationContext(), payload, bytes.NewBufferString(response), nil)

			span := requireSingleSpan(t, spans)
			assert.Equal(t, codes.Unset, span.Status().Code, response)
			assert.NotContains(t, attrMap(span.Attributes()), attribute.Key("http.response.status_code"), response)
		}
	})

	t.Run("in-memory reader is not read", func(t *testing.T) {
		spans, _ := setup(t)

		ctx := invocationContext()
		ictx := hooktest.NewMockHookContext(ctx, []byte(payload), nil)
		BeforeCallBytesHandlerFunc(ictx, ctx, []byte(payload), nil)
		stream := strings.NewReader(`{"statusCode":200}`)
		AfterCallBytesHandlerFunc(ictx, stream, nil)

		span := requireSingleSpan(t, spans)
		assert.NotContains(t, attrMap(span.Attributes()), attribute.Key("http.response.status_code"))
		assert.Equal(t, len(`{"statusCode":200}`), stream.Len(), "the response must stay unread")
	})

	t.Run("status code of a non-HTTP event is ignored", func(t *testing.T) {
		spans, _ := setup(t)

		invoke(invocationContext(), `{}`, bytes.NewBufferString(`{"statusCode":500}`), nil)

		span := requireSingleSpan(t, spans)
		assert.Equal(t, codes.Unset, span.Status().Code)
		assert.NotContains(t, attrMap(span.Attributes()), attribute.Key("http.response.status_code"))
	})
}

// streamingResponse has the shape of events.LambdaFunctionURLStreamingResponse,
// which aws-lambda-go v1.37.0 does not have.
type streamingResponse struct {
	StatusCode int
	Body       io.Reader
	closed     bool
}

func (r *streamingResponse) Read(p []byte) (int, error) {
	if r.StatusCode == 0 {
		r.StatusCode = http.StatusOK
	}
	return r.Body.Read(p)
}

func (r *streamingResponse) Close() error {
	r.closed = true
	return nil
}

func (*streamingResponse) ContentType() string {
	return "application/vnd.awslambda.http-integration-response"
}

func TestStreamedResponse(t *testing.T) {
	tests := []struct {
		name            string
		payload         string
		response        io.Reader
		wantContentType bool
		wantStatus      int64
		wantError       bool
	}{
		{
			name:            "function URL stream with a server error",
			payload:         functionURLEvent,
			response:        &streamingResponse{StatusCode: http.StatusBadGateway, Body: strings.NewReader("body")},
			wantContentType: true,
			wantStatus:      http.StatusBadGateway,
			wantError:       true,
		},
		{
			name:            "status code set while the stream is read",
			payload:         functionURLEvent,
			response:        &streamingResponse{Body: strings.NewReader("body")},
			wantContentType: true,
			wantStatus:      http.StatusOK,
		},
		{
			name:     "reader of a non-HTTP event",
			payload:  `{}`,
			response: struct{ io.Reader }{strings.NewReader("body")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spans, _ := setup(t)

			ctx := invocationContext()
			ictx := hooktest.NewMockHookContext(ctx, []byte(tt.payload), nil)
			BeforeCallBytesHandlerFunc(ictx, ctx, []byte(tt.payload), nil)
			AfterCallBytesHandlerFunc(ictx, tt.response, nil)
			assert.Empty(t, spans.Ended(), "the span must stay open while the response is sent")

			sent, ok := ictx.GetReturnVal(responseReturnIndex).(io.ReadCloser)
			require.True(t, ok, "handleInvoke closes the response after posting it")
			_, hasContentType := sent.(interface{ ContentType() string })
			assert.Equal(t, tt.wantContentType, hasContentType)
			body, err := io.ReadAll(sent)
			require.NoError(t, err)
			assert.Equal(t, "body", string(body))
			require.NoError(t, sent.Close())
			require.NoError(t, sent.Close())

			if inner, isStreaming := tt.response.(*streamingResponse); isStreaming {
				assert.True(t, inner.closed)
			}
			span := requireSingleSpan(t, spans)
			attrs := attrMap(span.Attributes())
			if tt.wantStatus == 0 {
				assert.NotContains(t, attrs, attribute.Key("http.response.status_code"))
			} else {
				assert.Equal(t, tt.wantStatus, attrs["http.response.status_code"].AsInt64())
			}
			if tt.wantError {
				assert.Equal(t, codes.Error, span.Status().Code)
			} else {
				assert.Equal(t, codes.Unset, span.Status().Code)
			}
		})
	}
}

func TestInMemoryResponseIsNotReplaced(t *testing.T) {
	for _, response := range []io.Reader{
		bytes.NewBufferString(`{"statusCode":200}`),
		bytes.NewReader([]byte(`{"statusCode":200}`)),
		strings.NewReader(`{"statusCode":200}`),
	} {
		spans, _ := setup(t)

		ctx := invocationContext()
		ictx := hooktest.NewMockHookContext(ctx, []byte(functionURLEvent), nil)
		BeforeCallBytesHandlerFunc(ictx, ctx, []byte(functionURLEvent), nil)
		AfterCallBytesHandlerFunc(ictx, response, nil)

		assert.Nil(t, ictx.GetReturnVal(responseReturnIndex))
		requireSingleSpan(t, spans)
	}
}

func TestInvokeError(t *testing.T) {
	tests := []struct {
		name           string
		invokeErr      *messages.InvokeResponse_Error
		wantType       string
		wantStacktrace string
	}{
		{
			name:      "returned error",
			invokeErr: &messages.InvokeResponse_Error{Message: "order not found", Type: "errorString"},
			wantType:  "errorString",
		},
		{
			name: "panic",
			invokeErr: &messages.InvokeResponse_Error{
				Message: "index out of range",
				Type:    "runtime.boundsError",
				StackTrace: []*messages.InvokeResponse_Error_StackFrame{
					{Path: "github.com/acme/orders/main.go", Line: 42, Label: "handle"},
					nil,
					{Path: "github.com/acme/orders/store.go", Line: 7, Label: "(*Store).Get"},
				},
				ShouldExit: true,
			},
			wantType: "runtime.boundsError",
			wantStacktrace: "handle\n\tgithub.com/acme/orders/main.go:42\n" +
				"(*Store).Get\n\tgithub.com/acme/orders/store.go:7\n",
		},
		{
			name:      "error without a type",
			invokeErr: &messages.InvokeResponse_Error{Message: "boom"},
			wantType:  "_OTHER",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spans, logs := setup(t)

			invoke(invocationContext(), `{}`, nil, tt.invokeErr)

			span := requireSingleSpan(t, spans)
			assert.Equal(t, codes.Error, span.Status().Code)
			assert.Equal(t, tt.invokeErr.Message, span.Status().Description)
			assert.Equal(t, tt.wantType, attrMap(span.Attributes())["error.type"].AsString())
			assert.Empty(t, span.Events(), "the error is a log record, not a span event")

			records := logs.all()
			require.Len(t, records, 1)
			record := records[0]
			assert.Equal(t, log.SeverityError, record.Severity())
			assert.Equal(t, tt.invokeErr.Message, record.Body().AsString())
			assert.Equal(t, span.SpanContext().TraceID(), record.TraceID())
			assert.Equal(t, span.SpanContext().SpanID(), record.SpanID())

			recordAttrs := make(map[attribute.Key]attribute.Value)
			record.WalkAttributes(func(kv attribute.KeyValue) bool {
				recordAttrs[kv.Key] = kv.Value
				return true
			})
			assert.Equal(t, tt.wantType, recordAttrs["exception.type"].AsString())
			assert.Equal(t, tt.invokeErr.Message, recordAttrs["exception.message"].AsString())
			if tt.wantStacktrace == "" {
				assert.NotContains(t, recordAttrs, attribute.Key("exception.stacktrace"))
			} else {
				assert.Equal(t, tt.wantStacktrace, recordAttrs["exception.stacktrace"].AsString())
			}
		})
	}
}

func TestDisabled(t *testing.T) {
	spans, logs := setup(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "aws_lambda")

	ctx := invocationContext()
	ictx := hooktest.NewMockHookContext(ctx, []byte(`{}`), nil)
	BeforeCallBytesHandlerFunc(ictx, ctx, []byte(`{}`), nil)
	AfterCallBytesHandlerFunc(ictx, nil, &messages.InvokeResponse_Error{Message: "boom"})
	AfterHandleInvoke(hooktest.NewMockHookContext(), nil)

	assert.Equal(t, ctx, ictx.GetParam(contextParamIndex), "the handler context must stay untouched")
	assert.Nil(t, ictx.GetData())
	assert.Empty(t, spans.Ended())
	assert.Empty(t, logs.all())
	assert.False(t, invoked.Load(), "a disabled invocation must not use up the cold start")
}

func TestAfterHookWithoutBeforeHook(t *testing.T) {
	spans, logs := setup(t)

	// The before hook returned early, so there is no span to end.
	assert.NotPanics(t, func() {
		AfterCallBytesHandlerFunc(hooktest.NewMockHookContext(), nil, &messages.InvokeResponse_Error{Message: "boom"})
	})
	assert.Empty(t, spans.Ended())
	assert.Empty(t, logs.all())
}

// traceReceiver is an OTLP/HTTP endpoint that keeps the body of every trace
// export request.
type traceReceiver struct {
	mu     sync.Mutex
	bodies [][]byte
}

func (r *traceReceiver) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	r.bodies = append(r.bodies, body)
	r.mu.Unlock()
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

func (r *traceReceiver) all() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([][]byte(nil), r.bodies...)
}

// setupRuntimeSDK has pkg/runtime set up the SDK as it does in an instrumented
// program, with a batch span processor that exports to the returned receiver
// only when it is flushed. AfterHandleInvoke flushes the providers of
// pkg/runtime, which are only reachable this way. Initialize also registers
// the SIGINT and SIGTERM handler of pkg/runtime in the test process.
func setupRuntimeSDK(t *testing.T) *traceReceiver {
	t.Helper()
	receiver := &traceReceiver{}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)

	t.Setenv("OTEL_SDK_DISABLED", "")
	t.Setenv("OTEL_TRACES_EXPORTER", "otlp")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_on")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", server.URL+"/v1/traces")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")
	t.Setenv("OTEL_LOGS_EXPORTER", "none")
	t.Setenv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")
	// One hour: only a flush exports within the test.
	t.Setenv("OTEL_BSP_SCHEDULE_DELAY", "3600000")

	prevTP, prevPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	prevErrorHandler := otel.GetErrorHandler()
	runtime.Initialize(runtime.Config{InstrumentationName: instrumentationName})
	t.Cleanup(func() {
		// A shut down provider flushes nothing, so later tests that call
		// AfterHandleInvoke do not export to the closed receiver.
		_ = runtime.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevPropagator)
		otel.SetErrorHandler(prevErrorHandler)
	})
	return receiver
}

func TestAfterHandleInvokeFlushes(t *testing.T) {
	tests := []struct {
		name     string
		enabled  string
		disabled string
	}{
		{name: "instrumentation enabled", enabled: "aws_lambda"},
		{name: "instrumentation disabled", disabled: "aws_lambda"},
		{name: "instrumentation not in the enabled list", enabled: "nethttp"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", tt.enabled)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", tt.disabled)
			receiver := setupRuntimeSDK(t)

			// A span of another instrumentation, such as the net/http client.
			const spanName = "downstream call of another instrumentation"
			_, span := otel.GetTracerProvider().Tracer("other").Start(context.Background(), spanName)
			span.End()
			require.Empty(t, receiver.all(), "the span must wait in the batch processor")

			AfterHandleInvoke(hooktest.NewMockHookContext(), nil)

			bodies := receiver.all()
			require.Len(t, bodies, 1)
			assert.Contains(t, string(bodies[0]), spanName)
		})
	}
}

// runtimeInvoke stands in for the unexported *lambda.invoke parameter of
// handleInvoke. It has the field that invocationDeadline reads; the
// integration test covers the struct of aws-lambda-go itself.
type runtimeInvoke struct {
	headers http.Header
}

// invokeWithDeadline returns an invoke parameter whose deadline header holds
// deadline, as the Runtime API sends it.
func invokeWithDeadline(deadline time.Time) *runtimeInvoke {
	headers := http.Header{}
	headers.Set(headerDeadlineMS, strconv.FormatInt(deadline.UnixMilli(), 10))
	return &runtimeInvoke{headers: headers}
}

// flushTimeout runs flushInvocation for a handleInvoke call with the invoke
// parameter param, and returns the timeout the flush got, measured from now,
// and whether the flush ran at all.
func flushTimeout(t *testing.T, param any, now time.Time) (time.Duration, bool) {
	t.Helper()
	var (
		timeout time.Duration
		flushed bool
	)
	flushInvocation(hooktest.NewMockHookContext(param, nil), now, func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		require.True(t, ok, "the flush must have a deadline")
		timeout = deadline.Sub(now)
		flushed = true
		return nil
	})
	return timeout, flushed
}

func TestFlushTimeout(t *testing.T) {
	setup(t)
	// The Runtime API sends the deadline in whole milliseconds.
	now := time.UnixMilli(1_700_000_000_000)

	malformed := &runtimeInvoke{headers: http.Header{}}
	malformed.headers.Set(headerDeadlineMS, "soon")

	tests := []struct {
		name        string
		param       any
		wantTimeout time.Duration
		wantSkipped bool
	}{
		{
			name:        "deadline far away",
			param:       invokeWithDeadline(now.Add(time.Minute)),
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "deadline just beyond the maximum timeout and the margin",
			param:       invokeWithDeadline(now.Add(maxFlushTimeout + flushMargin)),
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "deadline sooner than the maximum timeout",
			param:       invokeWithDeadline(now.Add(2 * time.Second)),
			wantTimeout: 2*time.Second - flushMargin,
		},
		{
			name:        "deadline one millisecond beyond the margin",
			param:       invokeWithDeadline(now.Add(flushMargin + time.Millisecond)),
			wantTimeout: time.Millisecond,
		},
		{
			name:        "deadline at the margin",
			param:       invokeWithDeadline(now.Add(flushMargin)),
			wantSkipped: true,
		},
		{
			name:        "deadline inside the margin",
			param:       invokeWithDeadline(now.Add(flushMargin / 2)),
			wantSkipped: true,
		},
		{
			name:        "deadline passed",
			param:       invokeWithDeadline(now.Add(-time.Second)),
			wantSkipped: true,
		},
		{
			name:        "deadline header missing",
			param:       &runtimeInvoke{headers: http.Header{}},
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "deadline header malformed",
			param:       malformed,
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "no headers",
			param:       &runtimeInvoke{},
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "invoke parameter missing",
			param:       nil,
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "invoke parameter is a nil pointer",
			param:       (*runtimeInvoke)(nil),
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "invoke parameter is not a pointer",
			param:       *invokeWithDeadline(now.Add(time.Second)),
			wantTimeout: maxFlushTimeout,
		},
		{
			name:        "invoke parameter without a headers field",
			param:       &struct{ id string }{id: testRequestID},
			wantTimeout: maxFlushTimeout,
		},
		{
			// A promoted field is not read: reading it through the nil
			// pointer would panic.
			name:        "invoke parameter with headers promoted through a nil embedded pointer",
			param:       &struct{ *runtimeInvoke }{},
			wantTimeout: maxFlushTimeout,
		},
		{
			name: "invoke parameter with headers of another type",
			param: &struct{ headers map[string]string }{
				headers: map[string]string{headerDeadlineMS: strconv.FormatInt(now.Add(time.Second).UnixMilli(), 10)},
			},
			wantTimeout: maxFlushTimeout,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			timeout, flushed := flushTimeout(t, tt.param, now)
			if tt.wantSkipped {
				assert.False(t, flushed, "the flush must be skipped")
				return
			}
			require.True(t, flushed, "the flush must run")
			assert.Equal(t, tt.wantTimeout, timeout)
		})
	}
}
