// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/propagators/autoprop"
	"go.opentelemetry.io/otel/propagation"
)

const xrayHeader = "X-Amzn-Trace-Id"

func TestNewTextMapPropagator(t *testing.T) {
	tests := []struct {
		name       string
		value      string
		wantFields []string
	}{
		{name: "unset", value: "", wantFields: []string{"traceparent", "tracestate", "baggage"}},
		{name: "xray-lambda alone", value: "xray-lambda", wantFields: []string{xrayHeader}},
		{
			name:       "xray-lambda with others",
			value:      "tracecontext,baggage,xray-lambda",
			wantFields: []string{"traceparent", "tracestate", "baggage", xrayHeader},
		},
		{name: "xray-lambda next to xray", value: "xray,xray-lambda", wantFields: []string{xrayHeader}},
		{name: "none wins", value: "none,xray-lambda", wantFields: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(propagatorsEnvVar, tt.value)
			assert.ElementsMatch(t, tt.wantFields, newTextMapPropagator().Fields())
		})
	}
}

// applicationPropagator stands in for an xray-lambda propagator that the
// application registers itself.
type applicationPropagator struct{ propagation.TraceContext }

func (applicationPropagator) Fields() []string { return []string{"application-field"} }

func TestNewTextMapPropagatorKeepsApplicationRegistration(t *testing.T) {
	// The registration cannot be undone, so it runs in a child process.
	if os.Getenv("OTELC_XRAY_LAMBDA_PROBE") == "1" {
		require.NotPanics(t, func() {
			autoprop.RegisterTextMapPropagator(xrayLambdaPropagator, applicationPropagator{})
		})
		t.Setenv(propagatorsEnvVar, "tracecontext,xray-lambda")
		assert.ElementsMatch(t,
			[]string{"traceparent", "tracestate", "application-field"},
			newTextMapPropagator().Fields())
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestNewTextMapPropagatorKeepsApplicationRegistration$", "-test.v")
	cmd.Env = append(os.Environ(), "OTELC_XRAY_LAMBDA_PROBE=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "--- PASS: TestNewTextMapPropagatorKeepsApplicationRegistration")
}
