// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"os"
	"slices"
	"strings"

	"go.opentelemetry.io/contrib/propagators/autoprop"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

const (
	propagatorsEnvVar = "OTEL_PROPAGATORS"
	// xrayLambdaPropagator is a value of OTEL_PROPAGATORS that the
	// specification defines and autoprop does not know. It is resolved here
	// rather than registered with autoprop, because autoprop panics when the
	// application later registers the same name itself.
	xrayLambdaPropagator = "xray-lambda"
	xrayPropagator       = "xray"
)

// newTextMapPropagator returns the propagator that OTEL_PROPAGATORS selects.
// The Lambda specific part of xray-lambda, reading the trace header of the
// invocation, belongs to the aws-lambda-go instrumentation. On every other
// carrier xray-lambda is the X-Ray propagator.
func newTextMapPropagator() propagation.TextMapPropagator {
	names := strings.Split(os.Getenv(propagatorsEnvVar), ",")
	if !slices.Contains(names, xrayLambdaPropagator) {
		return autoprop.NewTextMapPropagator()
	}
	if _, err := autoprop.TextMapPropagator(xrayLambdaPropagator); err == nil {
		// The application registered its own xray-lambda propagator.
		return autoprop.NewTextMapPropagator()
	}
	for i, name := range names {
		if name == xrayLambdaPropagator {
			names[i] = xrayPropagator
		}
	}
	// The list holds xray now, so autoprop returns a propagator even when it
	// reports other names as unknown.
	p, err := autoprop.TextMapPropagator(names...)
	if err != nil {
		otel.Handle(err)
	}
	return p
}
