// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

// Keep the net/http server instrumentation module in go.mod so
// otel.instrumentation.go can load its rules.
import (
	// Keeps the net/http server instrumentation module in go.mod.
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/server"
)
