// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import "go.opentelemetry.io/otelc-contrib/pkg/runtime"

// instrumentationKey names this instrumentation for the runtime
// OTEL_GO_ENABLED_INSTRUMENTATIONS / OTEL_GO_DISABLED_INSTRUMENTATIONS lists.
const instrumentationKey = "chi"

// chiEnabler controls whether chi instrumentation is enabled.
type chiEnabler struct{}

func (chiEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}
