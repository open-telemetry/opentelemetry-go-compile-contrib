// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package logrus

// Keep the SDK trace instrumentation module in go.mod so
// otel.instrumentation.go can load its rules.
import (
	// Keeps the SDK trace instrumentation module in go.mod.
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/go.opentelemetry.io/otel/sdk/trace/otelctrace"
)
