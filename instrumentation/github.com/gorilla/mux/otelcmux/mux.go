// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package server enriches the net/http server span with gorilla/mux's matched route.
// See schemas/otelc-contrib/groups/mux.yaml for the emission contract.
package server

import "go.opentelemetry.io/otelc-contrib/pkg/runtime"

// instrumentationKey names this instrumentation for the runtime
// OTEL_GO_ENABLED_INSTRUMENTATIONS / OTEL_GO_DISABLED_INSTRUMENTATIONS lists.
// Mux only enriches the span created by the net/http server instrumentation,
// so it carries its own key: disabling mux drops the route enrichment while
// leaving HTTP server spans in place.
const instrumentationKey = "mux"

// muxEnabler controls whether gorilla/mux instrumentation is enabled.
type muxEnabler struct{}

func (muxEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}
