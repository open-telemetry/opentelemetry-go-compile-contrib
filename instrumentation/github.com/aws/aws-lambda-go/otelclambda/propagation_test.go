// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelclambda

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/propagators/aws/xray"
	"go.opentelemetry.io/contrib/propagators/b3"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	clientTraceID     = "0af7651916cd43dd8448eb211c80319c"
	clientSpanID      = "b7ad6b7169203331"
	clientTraceparent = "00-" + clientTraceID + "-" + clientSpanID + "-01"

	// lambdaTraceContextKey is the plain string key under which aws-lambda-go
	// stores the X-Ray trace header of the invocation in the handler context.
	lambdaTraceContextKey = "x-amzn-trace-id"

	sqsEvent = `{"Records":[{"eventSource":"aws:sqs","body":"{}"}]}`
)

// fakeW3CContext stands in for a *lambdacontext.LambdaContext of an
// aws-lambda-go release that has the W3C method.
type fakeW3CContext map[string]string

func (f fakeW3CContext) W3C() map[string]string { return f }

// lambdaTracePropagator stands in for an xray-lambda propagator. It ignores
// the carrier and reads the X-Ray trace header of the invocation from the
// handler context, unless an earlier propagator already found a span context.
type lambdaTracePropagator struct{}

func (lambdaTracePropagator) Inject(context.Context, propagation.TextMapCarrier) {}

func (lambdaTracePropagator) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	header, _ := ctx.Value(lambdaTraceContextKey).(string)
	if header == "" {
		return ctx
	}
	return xray.Propagator{}.Extract(ctx, propagation.MapCarrier{"X-Amzn-Trace-Id": header})
}

func (lambdaTracePropagator) Fields() []string { return []string{"X-Amzn-Trace-Id"} }

// withLambdaTrace returns ctx with the X-Ray trace header stored the way
// aws-lambda-go stores it.
func withLambdaTrace(ctx context.Context) context.Context {
	//nolint:staticcheck // aws-lambda-go stores the header under this plain string key
	return context.WithValue(ctx, lambdaTraceContextKey, testXRayHeader)
}

// eventHeaders returns the headers of an HTTP event that carries a parent.
func eventHeaders() http.Header {
	headers := http.Header{}
	headers.Set("Traceparent", testTraceparent)
	return headers
}

func TestExtractParent(t *testing.T) {
	tests := []struct {
		name          string
		clientContext any
		headers       http.Header
		wantTraceID   string
		wantSpanID    string
	}{
		{
			name: "no parent",
		},
		{
			name:          "client context",
			clientContext: fakeW3CContext{"traceparent": clientTraceparent},
			wantTraceID:   clientTraceID,
			wantSpanID:    clientSpanID,
		},
		{
			name:        "event headers",
			headers:     eventHeaders(),
			wantTraceID: testTraceID,
			wantSpanID:  testSpanID,
		},
		{
			name:          "client context wins over event headers",
			clientContext: fakeW3CContext{"traceparent": clientTraceparent},
			headers:       eventHeaders(),
			wantTraceID:   clientTraceID,
			wantSpanID:    clientSpanID,
		},
		{
			name:          "client context with only baggage leaves the parent to the headers",
			clientContext: fakeW3CContext{"baggage": "tenant=acme"},
			headers:       eventHeaders(),
			wantTraceID:   testTraceID,
			wantSpanID:    testSpanID,
		},
		{
			// One source per invocation: the headers are not read once the
			// client context holds a trace field, even an invalid one.
			name:          "client context with a trace field is the only source",
			clientContext: fakeW3CContext{"traceparent": "garbage"},
			headers:       eventHeaders(),
		},
		{
			name:          "Lambda context of a release without W3C",
			clientContext: struct{}{},
			headers:       eventHeaders(),
			wantTraceID:   testTraceID,
			wantSpanID:    testSpanID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			initInstrumentation()

			got := extractParent(invocationContext(), tt.clientContext, tt.headers)

			sc := trace.SpanContextFromContext(got)
			if tt.wantTraceID == "" {
				assert.False(t, sc.IsValid())
				return
			}
			require.True(t, sc.IsValid())
			assert.True(t, sc.IsRemote())
			assert.Equal(t, tt.wantTraceID, sc.TraceID().String())
			assert.Equal(t, tt.wantSpanID, sc.SpanID().String())
		})
	}
}

func TestExtractParentChoosesSourceByPropagatorFields(t *testing.T) {
	setup(t)
	// The client context only carries W3C fields, which b3 does not read, so
	// the b3 header of the event is the parent.
	otel.SetTextMapPropagator(b3.New())
	initInstrumentation()

	headers := http.Header{}
	headers.Set("B3", testTraceID+"-"+testSpanID+"-1")
	clientContext := fakeW3CContext{"traceparent": clientTraceparent}

	got := extractParent(context.Background(), clientContext, headers)

	sc := trace.SpanContextFromContext(got)
	assert.Equal(t, testTraceID, sc.TraceID().String())
	assert.Equal(t, testSpanID, sc.SpanID().String())
}

func TestExtractParentKeepsBaggageOfItsSource(t *testing.T) {
	setup(t)
	initInstrumentation()

	clientContext := fakeW3CContext{"traceparent": clientTraceparent, "baggage": "tenant=acme"}
	headers := eventHeaders()
	headers.Set("Baggage", "tenant=other")

	got := extractParent(context.Background(), clientContext, headers)

	assert.Equal(t, clientTraceID, trace.SpanContextFromContext(got).TraceID().String())
	assert.Equal(t, "acme", baggage.FromContext(got).Member("tenant").Value())
}

func TestExtractParentReplacesSpanOfBaseContext(t *testing.T) {
	setup(t)
	initInstrumentation()

	// A span that is already in the handler context, for example through
	// lambda.WithContext, gives way to the parent that a source holds.
	base := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1},
		SpanID:  trace.SpanID{2},
	}))

	got := extractParent(base, nil, eventHeaders())

	assert.Equal(t, testTraceID, trace.SpanContextFromContext(got).TraceID().String())
}

func TestExtractParentUsesConfiguredPropagator(t *testing.T) {
	setup(t)
	// With no propagator, the headers of an event are not a parent.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	initInstrumentation()

	got := extractParent(context.Background(), nil, eventHeaders())

	assert.False(t, trace.SpanContextFromContext(got).IsValid())
}

func TestInvocationParentFromLambdaAwarePropagator(t *testing.T) {
	spans, _ := setup(t)
	// The event has no headers. The propagator still runs, and reads the
	// trace of the invocation from the handler context.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, lambdaTracePropagator{},
	))

	invoke(withLambdaTrace(invocationContext()), sqsEvent, bytes.NewBufferString(`null`), nil)

	span := requireSingleSpan(t, spans)
	assert.Equal(t, testXRayTraceID, span.SpanContext().TraceID().String())
	assert.Equal(t, testXRaySpanID, span.Parent().SpanID().String())
}

func TestExtractParentPrefersCarrierOverLambdaAwarePropagator(t *testing.T) {
	tests := []struct {
		name          string
		clientContext any
		headers       http.Header
		wantTraceID   string
	}{
		{
			name:          "client context",
			clientContext: fakeW3CContext{"traceparent": clientTraceparent},
			wantTraceID:   clientTraceID,
		},
		{
			name:        "event headers",
			headers:     eventHeaders(),
			wantTraceID: testTraceID,
		},
		{
			// The propagator would find the Lambda trace on the client
			// context carrier too, so a client context with only baggage
			// must not be chosen over the headers.
			name:          "event headers after a client context with only baggage",
			clientContext: fakeW3CContext{"baggage": "tenant=acme"},
			headers:       eventHeaders(),
			wantTraceID:   testTraceID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
				propagation.TraceContext{}, propagation.Baggage{}, lambdaTracePropagator{},
			))
			initInstrumentation()

			got := extractParent(withLambdaTrace(invocationContext()), tt.clientContext, tt.headers)

			assert.Equal(t, tt.wantTraceID, trace.SpanContextFromContext(got).TraceID().String())
		})
	}
}

func TestTraceCarrierFields(t *testing.T) {
	p := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}, lambdaTracePropagator{},
	)
	assert.ElementsMatch(t, []string{"traceparent", "tracestate", "x-amzn-trace-id"}, traceCarrierFields(p))
}
