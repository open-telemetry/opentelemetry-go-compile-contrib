// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelclambda

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"go.opentelemetry.io/otel/propagation"
)

// w3cClientContext is implemented by *lambdacontext.LambdaContext from the
// first aws-lambda-go release with aws/aws-lambda-go#646. The assertion keeps
// older releases working.
type w3cClientContext interface {
	W3C() map[string]string
}

// extractParent returns ctx with the remote parent of the invocation. It calls
// the global propagator once, on one source: the W3C fields of the client
// context (the direct caller) when they hold a trace field of that propagator,
// otherwise the event headers. Extract also runs when the event has no
// headers, so a propagator that reads the trace of the invocation itself, from
// ctx or the environment, still sets the parent. lc is a
// *lambdacontext.LambdaContext or nil.
func extractParent(ctx context.Context, lc any, headers http.Header) context.Context {
	if w3c, ok := lc.(w3cClientContext); ok {
		if fields := w3c.W3C(); holdsTraceField(fields) {
			return propagator.Extract(ctx, propagation.MapCarrier(fields))
		}
	}
	return propagator.Extract(ctx, propagation.HeaderCarrier(headers))
}

// holdsTraceField reports whether fields has a key that the global propagator
// reads a span context from. Baggage fields do not count: they cannot parent
// a span, so a client context with only baggage must not hide the parent in
// the event headers.
func holdsTraceField(fields map[string]string) bool {
	for key := range fields {
		if slices.Contains(traceFields, strings.ToLower(key)) {
			return true
		}
	}
	return false
}

// traceCarrierFields returns the lowercased fields of p, without the fields of
// the W3C baggage propagator.
func traceCarrierFields(p propagation.TextMapPropagator) []string {
	baggageFields := propagation.Baggage{}.Fields()
	fields := make([]string, 0, len(p.Fields()))
	for _, field := range p.Fields() {
		field = strings.ToLower(field)
		if !slices.Contains(baggageFields, field) && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	return fields
}
