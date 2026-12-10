// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Log correlation reads the active span from GLS, which is populated by the
// SDK trace instrumentation. otelc reads this nested tool file so its rules
// load alongside this module even when the application does not import it.

//go:build tools

package tools

import (
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/go.opentelemetry.io/otel/sdk/trace/otelctrace"
)
