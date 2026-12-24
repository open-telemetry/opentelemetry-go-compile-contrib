// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otel

import (
	// Keep the trace API used by the injected files in the module graph.
	_ "go.opentelemetry.io/otel/trace"
)
