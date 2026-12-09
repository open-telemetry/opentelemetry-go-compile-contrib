// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/lambdacontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	clientTraceID     = "0af7651916cd43dd8448eb211c80319c"
	clientSpanID      = "b7ad6b7169203331"
	clientTraceparent = "00-" + clientTraceID + "-" + clientSpanID + "-01"

	lambdaTraceID     = "5759e988bd862e3fe1be46a994272793"
	lambdaSpanID      = "53995c3f42cd8ad8"
	lambdaTraceparent = "00-" + lambdaTraceID + "-" + lambdaSpanID + "-01"

	sqsEvent = `{"Records":[{"eventSource":"aws:sqs","body":"{}"}]}`
)

// fakeW3CContext stands in for a *lambdacontext.LambdaContext of an
// aws-lambda-go release that has the W3C method.
type fakeW3CContext map[string]string

func (f fakeW3CContext) W3C() map[string]string { return f }

// lambdaTraceKey is the context key under which withLambdaTrace stores the
// trace of the invocation.
type lambdaTraceKey struct{}

// lambdaTracePropagator stands in for an xray-lambda propagator. It ignores
// the carrier and reads the trace of the invocation from the handler context,
// where aws-lambda-go keeps the X-Ray trace header. The test stores a
// traceparent instead, so that the W3C propagator can parse it.
type lambdaTracePropagator struct{}

func (lambdaTracePropagator) Inject(context.Context, propagation.TextMapCarrier) {}

func (lambdaTracePropagator) Extract(ctx context.Context, _ propagation.TextMapCarrier) context.Context {
	traceparent, _ := ctx.Value(lambdaTraceKey{}).(string)
	return propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": traceparent})
}

func (lambdaTracePropagator) Fields() []string { return []string{"X-Amzn-Trace-Id"} }

// withLambdaTrace returns ctx with the trace of the invocation, as the
// handler context carries it.
func withLambdaTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, lambdaTraceKey{}, lambdaTraceparent)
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
			// aws-lambda-go v1.37.0 has no W3C method.
			name:          "Lambda context of a release without W3C",
			clientContext: &lambdacontext.LambdaContext{},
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
	// Without a trace propagator, traceparent is not a trace field, so the
	// client context is not the source, and the baggage of the headers is.
	otel.SetTextMapPropagator(propagation.Baggage{})
	initInstrumentation()

	clientContext := fakeW3CContext{"traceparent": clientTraceparent, "baggage": "tenant=client"}
	headers := http.Header{}
	headers.Set("Baggage", "tenant=event")

	got := extractParent(context.Background(), clientContext, headers)

	assert.Equal(t, "event", baggage.FromContext(got).Member("tenant").Value())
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
	assert.Equal(t, lambdaTraceID, span.SpanContext().TraceID().String())
	assert.Equal(t, lambdaSpanID, span.Parent().SpanID().String())
}

func TestTraceCarrierFields(t *testing.T) {
	p := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{}, propagation.Baggage{}, lambdaTracePropagator{},
	)
	assert.ElementsMatch(t, []string{"traceparent", "tracestate", "x-amzn-trace-id"}, traceCarrierFields(p))
}
