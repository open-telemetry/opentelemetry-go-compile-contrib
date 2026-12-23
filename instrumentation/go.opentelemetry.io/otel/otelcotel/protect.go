//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	_ "unsafe"

	"go.opentelemetry.io/otel/trace"
)

// The guard lives in the OTel API, which pkg/runtime cannot import by its internal path.
//
//go:linkname otelcProtectTracerProvider go.opentelemetry.io/otel/internal/global.otelcProtectTracerProvider
func otelcProtectTracerProvider(provider trace.TracerProvider)
