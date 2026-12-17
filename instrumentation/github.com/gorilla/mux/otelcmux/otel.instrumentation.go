// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Gorilla Mux instrumentation enriches the enclosing net/http server span with route
// metadata. otelc reads this nested tool file so the net/http server rules load
// alongside this module even when the application does not import them.

//go:build tools

package tools

import (
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/server"
)
