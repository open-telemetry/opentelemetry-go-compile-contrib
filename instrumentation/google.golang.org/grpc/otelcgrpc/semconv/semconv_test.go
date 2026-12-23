// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/metadata"
)

func TestMetadataSupplier(t *testing.T) {
	md := metadata.MD{}
	supplier := NewMetadataSupplier(&md)

	// Test Set and Get
	supplier.Set("key1", "value1")
	assert.Equal(t, "value1", supplier.Get("key1"))

	// Test Get non-existent key
	assert.Empty(t, supplier.Get("non-existent"))

	// Test Keys
	supplier.Set("key2", "value2")
	keys := supplier.Keys()
	assert.Len(t, keys, 2)
	assert.Contains(t, keys, "key1")
	assert.Contains(t, keys, "key2")
}

func TestInject(t *testing.T) {
	propagator := propagation.TraceContext{}
	ctx := t.Context()

	// Create a context with trace info
	// Note: In a real scenario, you'd have an active span
	ctx = Inject(ctx, propagator)

	// Verify metadata was added to context
	md, ok := metadata.FromOutgoingContext(ctx)
	require.True(t, ok)
	require.NotNil(t, md)
}

func TestExtract(t *testing.T) {
	propagator := propagation.TraceContext{}

	// Create incoming context with metadata
	md := metadata.MD{
		"traceparent": []string{"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0aa902b7-01"},
	}
	ctx := metadata.NewIncomingContext(t.Context(), md)

	// Extract should work
	extractedCtx := Extract(ctx, propagator)
	require.NotNil(t, extractedCtx)
}

func TestInject_ReplacesStaleTraceHeaders(t *testing.T) {
	propagator := propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)

	newSpanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{9, 8, 7, 6, 5, 4, 3, 2, 1, 0, 1, 2, 3, 4, 5, 6},
		SpanID:     newSpanID,
		TraceFlags: trace.FlagsSampled,
	})

	baseMD := metadata.Pairs(
		"x-app", "keep",
		"traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		"tracestate", "vendor=old-hop",
		"baggage", "tenant=old",
	)
	ctx := metadata.NewOutgoingContext(trace.ContextWithSpanContext(t.Context(), sc), baseMD)

	outCtx := Inject(ctx, propagator)
	outMD, ok := metadata.FromOutgoingContext(outCtx)
	require.True(t, ok)

	require.Len(t, outMD.Get("traceparent"), 1)
	assert.Contains(t, outMD.Get("traceparent")[0], newSpanID.String())
	assert.Empty(t, outMD.Get("tracestate"), "previous hop's tracestate must not survive")
	assert.Empty(t, outMD.Get("baggage"), "previous hop's baggage must not survive")
	assert.Equal(t, []string{"keep"}, outMD.Get("x-app"), "non-trace metadata must be kept")
	assert.Equal(t, []string{"vendor=old-hop"}, baseMD.Get("tracestate"), "caller's metadata must stay unchanged")
}
