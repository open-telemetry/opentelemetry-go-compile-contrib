// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package awslambda provides compile-time instrumentation for
// github.com/aws/aws-lambda-go. It creates one SERVER span per invocation and
// flushes telemetry before the execution environment can be frozen.
package awslambda

import (
	"context"
	"io"
	"net/http"
	"os"
	"reflect"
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
	invokeParamIndex    = 0

	resourceDetectorName = "aws_lambda"

	// maxFlushTimeout bounds the flush after an invocation.
	maxFlushTimeout = 5 * time.Second
	// flushMargin is the time the flush leaves before the deadline of the
	// invocation. ForceFlush returns as soon as its context is done, while an
	// export carries on in the background, so the margin only has to cover
	// returning from handleInvoke and the request for the next event, which is
	// what ends the invocation for Lambda. That takes a few milliseconds on an
	// idle CPU, but a function with little memory gets a fraction of a vCPU and
	// can be descheduled for tens of milliseconds, and the deadline itself has
	// millisecond resolution. 200 ms covers that with room to spare and still
	// leaves most of the remaining time of a short function to the flush.
	flushMargin = 200 * time.Millisecond
	// headerDeadlineMS is the Runtime API header with the deadline of the
	// invocation in Unix milliseconds. aws-lambda-go derives the deadline of
	// the handler context from it.
	headerDeadlineMS = "Lambda-Runtime-Deadline-Ms"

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
// while Lambda may freeze the environment. The flush delays the next
// invocation, is billed, and counts towards the function timeout, so it ends
// before the deadline of the invocation, see flushInvocation.
//
// The flush runs even when this instrumentation is disabled, so the telemetry
// of other instrumentations is still delivered. Without SDK providers, for
// example with OTEL_SDK_DISABLED=true or every exporter set to none,
// runtime.ForceFlush has nothing to do.
func AfterHandleInvoke(ictx hook.HookContext, _ error) {
	if !runtime.Ready() {
		return
	}
	// ForceFlush logs failures itself.
	flushInvocation(ictx, time.Now(), runtime.ForceFlush)
}

// flushInvocation calls flush with a context that ends flushMargin before the
// deadline of the invocation that handleInvoke handled, and maxFlushTimeout
// after now at the latest. When the deadline is unknown, the flush gets
// maxFlushTimeout.
//
// Lambda ends the invocation only when the runtime requests the next event. An
// invocation that runs past its deadline is reported as timed out and resets
// the execution environment, although its result was already posted.
//
// When the invocation has no more than flushMargin left, there is no time left
// once the margin is reserved: the flush would start with an expired context
// and only log errors, so it is skipped. The telemetry stays buffered for the
// flush after the next invocation.
func flushInvocation(ictx hook.HookContext, now time.Time, flush func(context.Context) error) {
	limit := now.Add(maxFlushTimeout)
	if deadline, ok := invocationDeadline(ictx.GetParam(invokeParamIndex)); !ok {
		runtime.Logger().Debug("AWS Lambda invocation deadline unknown, flushing with the maximum timeout",
			"timeout", maxFlushTimeout)
	} else if cutoff := deadline.Add(-flushMargin); !cutoff.After(now) {
		runtime.Logger().Debug("AWS Lambda invocation has no time left to flush telemetry, skipping the flush",
			"deadline", deadline)
		return
	} else if cutoff.Before(limit) {
		limit = cutoff
	}
	ctx, cancel := context.WithDeadline(context.Background(), limit)
	defer cancel()
	_ = flush(ctx)
}

// invocationDeadline reads the deadline of an invocation from the
// Lambda-Runtime-Deadline-Ms header that the unexported *lambda.invoke
// parameter of handleInvoke holds, as aws-lambda-go does for the handler
// context. It reports false when the parameter does not have that shape or the
// header is missing or malformed.
//
// The deadline is not handed over from the hooks on callBytesHandlerFunc,
// whose context carries it. They run on the goroutine of handleInvoke, also
// when invocations run concurrently, but hook data has no per-goroutine
// storage short of the goroutine-local storage of a newer otelc. A handed-over
// value would also have to be cleared when handleInvoke fails before it calls
// callBytesHandlerFunc, and the before hook does nothing while the
// instrumentation is disabled. reflect only reads the field; if a release
// renames it or changes its type, the flush falls back to maxFlushTimeout.
func invocationDeadline(param any) (time.Time, bool) {
	v := reflect.ValueOf(param)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		return time.Time{}, false
	}
	// Only a direct field: Value.FieldByName panics on a field promoted
	// through a nil embedded pointer.
	field, ok := v.Elem().Type().FieldByName("headers")
	if !ok || len(field.Index) != 1 || field.Type != reflect.TypeFor[http.Header]() {
		return time.Time{}, false
	}
	headers := v.Elem().Field(field.Index[0])
	values := headers.MapIndex(reflect.ValueOf(headerDeadlineMS))
	if !values.IsValid() || values.Len() == 0 {
		return time.Time{}, false
	}
	ms, err := strconv.ParseInt(values.Index(0).String(), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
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
