// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.opentelemetry.io/otel/trace"
)

func TestDefaultTraceAndSpanID(t *testing.T) {
	traceAndSpanIDFunc = defaultTraceAndSpanID
	traceID, spanID := GetTraceAndSpanID()
	assert.Equal(t, "", traceID)
	assert.Equal(t, "", spanID)
}

func TestRegisterTraceAndSpanIDFunc(t *testing.T) {
	original := traceAndSpanIDFunc
	defer func() { traceAndSpanIDFunc = original }()

	RegisterTraceAndSpanIDFunc(func() (string, string) {
		return "abc123", "def456"
	})

	traceID, spanID := GetTraceAndSpanID()
	assert.Equal(t, "abc123", traceID)
	assert.Equal(t, "def456", spanID)
}

func TestRegisterTraceAndSpanIDFunc_TraceOnly(t *testing.T) {
	original := traceAndSpanIDFunc
	defer func() { traceAndSpanIDFunc = original }()

	RegisterTraceAndSpanIDFunc(func() (string, string) {
		return "abc123", ""
	})

	traceID, spanID := GetTraceAndSpanID()
	assert.Equal(t, "abc123", traceID)
	assert.Equal(t, "", spanID)
}

func TestSpanFromContextWithoutGLS(t *testing.T) {
	var nilCtx context.Context
	bgCtx := context.Background() //nolint:usetesting // verifies behavior with context.Background
	todoCtx := context.TODO()     //nolint:usetesting // verifies behavior with context.TODO
	assert.False(t, SpanFromContextWithoutGLS(nilCtx).SpanContext().IsValid())
	assert.False(t, SpanFromContextWithoutGLS(bgCtx).SpanContext().IsValid())
	assert.False(t, SpanFromContextWithoutGLS(todoCtx).SpanContext().IsValid())

	type ctxKey struct{}
	withVal := context.WithValue(t.Context(), ctxKey{}, "value")
	assert.False(t, SpanFromContextWithoutGLS(withVal).SpanContext().IsValid())

	sc := trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{1},
		SpanID:     trace.SpanID{2},
		TraceFlags: trace.FlagsSampled,
	})
	withSpan := trace.ContextWithSpanContext(t.Context(), sc)
	assert.Equal(t, sc, SpanFromContextWithoutGLS(withSpan).SpanContext())
}

func TestSpanFromContextWithoutGLSDoesNotAllocate(t *testing.T) {
	original := spanFromGLSFunc
	RegisterSpanFromGLSFunc(defaultSpanFromGLS)
	defer RegisterSpanFromGLSFunc(original)

	type key struct{}
	ctx := context.WithValue(t.Context(), key{}, "v")
	assert.Zero(t, testing.AllocsPerRun(100, func() {
		SpanFromContextWithoutGLS(ctx)
	}))
}

func TestWithoutGLSFallback(t *testing.T) {
	var nilCtx context.Context
	ctx := t.Context()
	assert.False(t, IsGLSFallbackDisabled(nilCtx))
	assert.False(t, IsGLSFallbackDisabled(ctx))

	marked := WithoutGLSFallback(ctx)
	assert.True(t, IsGLSFallbackDisabled(marked))
	assert.Same(t, marked, WithoutGLSFallback(marked))
	assert.False(t, IsGLSFallbackDisabled(ctx))
	assert.True(t, IsGLSFallbackDisabled(WithoutGLSFallback(nilCtx)))
}
