// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelclambda

import (
	"context"
	"net/http"

	"go.opentelemetry.io/contrib/propagators/aws/xray"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const (
	// xrayTraceContextKey is the plain string key under which aws-lambda-go
	// stores the invocation's X-Ray trace header in the handler context.
	xrayTraceContextKey = "x-amzn-trace-id"
	xrayTraceHeader     = "X-Amzn-Trace-Id"
)

// w3cClientContext is implemented by *lambdacontext.LambdaContext from the
// first aws-lambda-go release with aws/aws-lambda-go#646. The assertion keeps
// older releases working.
type w3cClientContext interface {
	W3C() map[string]string
}

// extractParent returns ctx with the remote parent of the invocation, taken
// from the first source that holds one: the W3C fields of the client context
// (the direct caller), the event headers, then, with xray-lambda configured,
// the X-Ray trace header. lc is a *lambdacontext.LambdaContext or nil.
func extractParent(ctx context.Context, lc any, headers http.Header) context.Context {
	if w3c, ok := lc.(w3cClientContext); ok {
		if fields := w3c.W3C(); len(fields) > 0 {
			if parent, found := extractRemote(ctx, propagator, propagation.MapCarrier(fields)); found {
				return parent
			}
		}
	}
	if len(headers) > 0 {
		if parent, found := extractRemote(ctx, propagator, propagation.HeaderCarrier(headers)); found {
			return parent
		}
	}
	if useXRayTrace {
		// Read the handler context, not _X_AMZN_TRACE_ID as the semantic
		// conventions do: recent aws-lambda-go releases leave it unset under
		// concurrent invocations.
		if header, _ := ctx.Value(xrayTraceContextKey).(string); header != "" {
			carrier := propagation.MapCarrier{xrayTraceHeader: header}
			if parent, found := extractRemote(ctx, xray.Propagator{}, carrier); found {
				return parent
			}
		}
	}
	return ctx
}

// extractRemote extracts from carrier and reports whether that produced a
// span context other than the one ctx already had.
func extractRemote(
	ctx context.Context,
	p propagation.TextMapPropagator,
	carrier propagation.TextMapCarrier,
) (context.Context, bool) {
	parent := p.Extract(ctx, carrier)
	sc := trace.SpanContextFromContext(parent)
	return parent, sc.IsValid() && !sc.Equal(trace.SpanContextFromContext(ctx))
}
