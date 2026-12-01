// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import "context"

type (
	suppressHTTPClientKey struct{}
	suppressSQLDriverKey  struct{}
)

// SuppressHTTPClientInstrumentation returns a context that signals the net/http
// client hook to skip span creation. Use this from higher-level instrumentations
// (e.g., GenAI) that already create a more specific span.
func SuppressHTTPClientInstrumentation(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressHTTPClientKey{}, true)
}

// IsHTTPClientInstrumentationSuppressed reports whether the context carries the
// suppression flag set by SuppressHTTPClientInstrumentation.
func IsHTTPClientInstrumentationSuppressed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(suppressHTTPClientKey{}).(bool)
	return v
}

// SuppressSQLDriverInstrumentation returns a context that signals underlying
// SQL driver instrumentations (e.g., otelcpgx) to skip span creation when a
// database/sql operation is already instrumented by otelcsql.
func SuppressSQLDriverInstrumentation(ctx context.Context) context.Context {
	return context.WithValue(ctx, suppressSQLDriverKey{}, true)
}

// IsSQLDriverInstrumentationSuppressed reports whether the context carries the
// suppression flag set by SuppressSQLDriverInstrumentation.
func IsSQLDriverInstrumentationSuppressed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(suppressSQLDriverKey{}).(bool)
	return v
}
