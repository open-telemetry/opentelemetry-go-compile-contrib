//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package global

import (
	"sync"
	_ "unsafe"

	"go.opentelemetry.io/otel/trace"
)

// Only pkg/runtime publishes a non-nil SDK provider here. A setter already
// in flight must either finish its store first or see the guard and stop.
var otelcGuard struct {
	sync.Mutex
	provider trace.TracerProvider
}

//go:linkname otelcProtectTracerProvider
func otelcProtectTracerProvider(provider trace.TracerProvider) {
	otelcGuard.Lock()
	otelcGuard.provider = provider
	otelcGuard.Unlock()
}
