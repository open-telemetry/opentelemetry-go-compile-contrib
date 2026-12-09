// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package awslambda provides compile-time instrumentation for
// github.com/aws/aws-lambda-go. It creates one SERVER span per invocation and
// flushes telemetry before the execution environment can be frozen.
package awslambda

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-lambda-go/lambda/messages"
	"github.com/aws/aws-lambda-go/lambdacontext"
	lambdadetector "go.opentelemetry.io/contrib/detectors/aws/lambda"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otelc/pkg/hook"

	lambdasemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/aws/aws-lambda-go/otelclambda/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/aws/aws-lambda-go/otelclambda"
	instrumentationKey  = "AWS_LAMBDA"

	contextParamIndex   = 0
	responseReturnIndex = 0

	resourceDetectorName = "aws_lambda"

	flushTimeout = 5 * time.Second

	initTypeProvisioned = "provisioned-concurrency"
)

//nolint:gochecknoglobals // per-process hook state shared by all invocations
var (
	tracer          trace.Tracer
	eventLogger     log.Logger
	propagator      propagation.TextMapPropagator
	traceFields     []string
	functionName    string
	functionVersion string
	initOnce        sync.Once

	invoked atomic.Bool
)

type lambdaEnabler struct{}

func (lambdaEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = lambdaEnabler{} //nolint:gochecknoglobals // stateless enable gate

func init() {
	if !enabler.Enable() {
		return
	}
	runtime.RegisterResourceDetector(resourceDetectorName, lambdadetector.NewResourceDetector())
}

func initInstrumentation() {
	initOnce.Do(func() {
		version := runtime.ModuleVersion()
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(version),
			trace.WithSchemaURL(semconv.SchemaURL),
		)
		eventLogger = otel.GetLoggerProvider().Logger(
			instrumentationName,
			log.WithInstrumentationVersion(version),
			log.WithSchemaURL(semconv.SchemaURL),
		)
		propagator = otel.GetTextMapPropagator()
		traceFields = traceCarrierFields(propagator)
		functionName = os.Getenv("AWS_LAMBDA_FUNCTION_NAME")
		functionVersion = os.Getenv("AWS_LAMBDA_FUNCTION_VERSION")
		runtime.Logger().Info("AWS Lambda instrumentation initialized")
	})
}

// invocation carries the span from BeforeCallBytesHandlerFunc to
// AfterCallBytesHandlerFunc.
type invocation struct {
	ctx    context.Context
	span   trace.Span
	isHTTP bool
}

// BeforeCallBytesHandlerFunc starts the invocation span and hands the handler
// a context that carries it. The last parameter is the unexported
// lambda.handlerFunc.
//
//nolint:revive,spancheck // otelc puts the HookContext before ctx; the span ends in AfterCallBytesHandlerFunc
func BeforeCallBytesHandlerFunc(ictx hook.HookContext, ctx context.Context, payload []byte, _ any) {
	if !runtime.Ready() || !enabler.Enable() {
		return
	}
	if ctx == nil {
		return
	}
	initInstrumentation()

	lc, _ := lambdacontext.FromContext(ctx)
	ev := parseEvent(payload)

	req := lambdasemconv.Request{
		FunctionName:    functionName,
		FunctionVersion: functionVersion,
		ColdStart:       coldStart(),
		HTTP:            ev.request,
	}
	// A typed nil would pass the w3cClientContext assertion and panic in W3C().
	var clientContext any
	if lc != nil {
		clientContext = lc
		req.RequestID = lc.AwsRequestID
		req.InvokedARN = lc.InvokedFunctionArn
	}

	ctx, span := tracer.Start(
		extractParent(ctx, clientContext, ev.headers),
		lambdasemconv.SpanName(req),
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(lambdasemconv.TraceAttrs(req)...),
	)

	ictx.SetParam(contextParamIndex, ctx)
	ictx.SetData(&invocation{ctx: ctx, span: span, isHTTP: ev.isHTTP()})
}

// AfterCallBytesHandlerFunc ends the invocation span, or hands it to the
// response when that is still being produced. callBytesHandlerFunc recovers a
// handler panic into invokeErr, so a panic arrives here as an error.
func AfterCallBytesHandlerFunc(ictx hook.HookContext, response io.Reader, invokeErr *messages.InvokeResponse_Error) {
	inv, ok := ictx.GetData().(*invocation)
	if !ok || inv == nil || inv.span == nil {
		return
	}
	if invokeErr == nil && sentLater(response) {
		ictx.SetReturnVal(responseReturnIndex, newSentResponse(inv, response))
		return
	}
	defer inv.span.End()

	if invokeErr != nil {
		recordInvokeError(inv.ctx, inv.span, invokeErr)
		return
	}
	if inv.isHTTP {
		recordHTTPResponse(inv.span, response)
	}
}

// AfterHandleInvoke flushes telemetry after each invocation. handleInvoke
// returns once the result is posted and before the next event is requested,
// while Lambda may freeze the environment. The flush therefore delays the next
// invocation and is billed, but cannot fail this one.
//
// The flush runs even when this instrumentation is disabled, so the telemetry
// of other instrumentations is still delivered. Without SDK providers, for
// example with OTEL_SDK_DISABLED=true or every exporter set to none,
// runtime.ForceFlush has nothing to do.
func AfterHandleInvoke(_ hook.HookContext, _ error) {
	if !runtime.Ready() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
	defer cancel()
	// ForceFlush logs failures itself.
	_ = runtime.ForceFlush(ctx)
}

// coldStart reports whether this is the first invocation of the execution
// environment. An environment with provisioned concurrency is initialized
// ahead of time, so its first invocation is not a cold start.
func coldStart() bool {
	if invoked.Swap(true) {
		return false
	}
	return os.Getenv("AWS_LAMBDA_INITIALIZATION_TYPE") != initTypeProvisioned
}

// recordInvokeError fails the span and emits the error as a log record with
// the exception.* attributes, not as a span event: the semantic conventions
// say errors SHOULD be recorded as log records, and exceptions on spans are
// deprecated.
func recordInvokeError(ctx context.Context, span trace.Span, invokeErr *messages.InvokeResponse_Error) {
	errType := invokeErr.Type
	if errType == "" {
		errType = semconv.ErrorTypeOther.Value.AsString()
	}
	span.SetStatus(codes.Error, invokeErr.Message)
	span.SetAttributes(semconv.ErrorTypeKey.String(errType))

	attrs := []attribute.KeyValue{
		semconv.ExceptionType(errType),
		semconv.ExceptionMessage(invokeErr.Message),
	}
	if stack := formatStackTrace(invokeErr.StackTrace); stack != "" {
		attrs = append(attrs, semconv.ExceptionStacktrace(stack))
	}

	var record log.Record
	record.SetTimestamp(time.Now())
	record.SetSeverity(log.SeverityError)
	record.SetSeverityText("ERROR")
	record.SetBody(attribute.StringValue(invokeErr.Message))
	record.AddAttributes(attrs...)
	eventLogger.Emit(ctx, record)
}

func formatStackTrace(frames []*messages.InvokeResponse_Error_StackFrame) string {
	lines := make([]string, 0, len(frames))
	for _, frame := range frames {
		if frame == nil {
			continue
		}
		lines = append(lines, frame.Label+"\n\t"+frame.Path+":"+strconv.Itoa(int(frame.Line))+"\n")
	}
	return strings.Join(lines, "")
}
