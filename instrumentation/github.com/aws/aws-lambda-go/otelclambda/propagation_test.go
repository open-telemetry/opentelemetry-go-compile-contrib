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
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	clientTraceID     = "0af7651916cd43dd8448eb211c80319c"
	clientSpanID      = "b7ad6b7169203331"
	clientTraceparent = "00-" + clientTraceID + "-" + clientSpanID + "-01"
)

// fakeW3CContext stands in for a *lambdacontext.LambdaContext of an
// aws-lambda-go release that has the W3C method.
type fakeW3CContext map[string]string

func (f fakeW3CContext) W3C() map[string]string { return f }

func eventHeaders(traceparent string) http.Header {
	headers := http.Header{}
	headers.Set("Traceparent", traceparent)
	return headers
}

func TestExtractParent(t *testing.T) {
	tests := []struct {
		name          string
		clientContext any
		headers       http.Header
		xrayHeader    string
		xrayLambda    bool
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
			headers:     eventHeaders(testTraceparent),
			wantTraceID: testTraceID,
			wantSpanID:  testSpanID,
		},
		{
			name:        "X-Ray trace header",
			xrayHeader:  testXRayHeader,
			xrayLambda:  true,
			wantTraceID: testXRayTraceID,
			wantSpanID:  testXRaySpanID,
		},
		{
			name:       "X-Ray trace header is ignored without xray-lambda",
			xrayHeader: testXRayHeader,
		},
		{
			name:          "client context wins over event headers and X-Ray",
			clientContext: fakeW3CContext{"traceparent": clientTraceparent},
			headers:       eventHeaders(testTraceparent),
			xrayHeader:    testXRayHeader,
			xrayLambda:    true,
			wantTraceID:   clientTraceID,
			wantSpanID:    clientSpanID,
		},
		{
			name:        "event headers win over X-Ray",
			headers:     eventHeaders(testTraceparent),
			xrayHeader:  testXRayHeader,
			xrayLambda:  true,
			wantTraceID: testTraceID,
			wantSpanID:  testSpanID,
		},
		{
			name:          "client context without a trace falls through to the headers",
			clientContext: fakeW3CContext{"baggage": "tenant=acme"},
			headers:       eventHeaders(testTraceparent),
			wantTraceID:   testTraceID,
			wantSpanID:    testSpanID,
		},
		{
			name:          "invalid sources fall through to X-Ray",
			clientContext: fakeW3CContext{"traceparent": "garbage"},
			headers:       eventHeaders("00-00000000000000000000000000000000-0000000000000000-01"),
			xrayHeader:    testXRayHeader,
			xrayLambda:    true,
			wantTraceID:   testXRayTraceID,
			wantSpanID:    testXRaySpanID,
		},
		{
			name:       "X-Ray trace header without a parent segment",
			xrayHeader: "Root=1-5759e988-bd862e3fe1be46a994272793;Sampled=0",
			xrayLambda: true,
		},
		{
			name:          "Lambda context of a release without W3C",
			clientContext: struct{}{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setup(t)
			if tt.xrayLambda {
				t.Setenv("OTEL_PROPAGATORS", "tracecontext,baggage,xray-lambda")
			}
			initInstrumentation()

			got := extractParent(invocationContext(tt.xrayHeader), tt.clientContext, tt.headers)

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

func TestExtractParentKeepsBaggageOfItsSource(t *testing.T) {
	setup(t)
	initInstrumentation()

	clientContext := fakeW3CContext{"traceparent": clientTraceparent, "baggage": "tenant=acme"}
	headers := eventHeaders(testTraceparent)
	headers.Set("Baggage", "tenant=other")

	got := extractParent(context.Background(), clientContext, headers)

	assert.Equal(t, clientTraceID, trace.SpanContextFromContext(got).TraceID().String())
	assert.Equal(t, "acme", baggage.FromContext(got).Member("tenant").Value())
}

func TestExtractParentIgnoresSpanOfBaseContext(t *testing.T) {
	setup(t)
	initInstrumentation()

	// A span that is already in the handler context, for example through
	// lambda.WithContext, is not mistaken for a parent that a source held.
	base := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: trace.TraceID{1},
		SpanID:  trace.SpanID{2},
	}))
	_, found := extractRemote(base, propagator, propagation.MapCarrier{})
	assert.False(t, found)

	got := extractParent(base, nil, eventHeaders(testTraceparent))
	assert.Equal(t, testTraceID, trace.SpanContextFromContext(got).TraceID().String())
}

func TestExtractParentUsesConfiguredPropagator(t *testing.T) {
	setup(t)
	// With no propagator, the headers of an event are not a parent.
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
	initInstrumentation()

	got := extractParent(context.Background(), nil, eventHeaders(testTraceparent))

	assert.False(t, trace.SpanContextFromContext(got).IsValid())
}

func TestInvocationParentFromXRay(t *testing.T) {
	spans, _ := setup(t)
	t.Setenv("OTEL_PROPAGATORS", "xray-lambda")

	invoke(invocationContext(testXRayHeader), `{}`, bytes.NewBufferString(`null`), nil)

	span := requireSingleSpan(t, spans)
	assert.Equal(t, testXRayTraceID, span.SpanContext().TraceID().String())
	assert.Equal(t, testXRaySpanID, span.Parent().SpanID().String())
}
