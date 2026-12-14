// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package trace

import (
	"context"
	_ "unsafe"

	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

func afterSpanFromContext(ictx hook.HookContext, span trace.Span) {
	if !span.SpanContext().IsValid() {
		if ctx, ok := ictx.GetParam(0).(context.Context); ok && runtime.IsGLSFallbackDisabled(ctx) {
			return
		}
		glsSpan := runtime.GetSpanFromGLS()
		if glsSpan != nil {
			ictx.SetReturnVal(0, glsSpan)
		}
	}
}

// beforeNewSpan runs before the SDK's (*tracer).newSpan. For a span started
// with trace.WithNewRoot, newSpan hands the sampler a context that holds an
// empty span context. Without this hook, afterSpanFromContext would replace
// that empty span with the goroutine's active span, and a ParentBased sampler
// would sample the new trace as that span's child. On an unsampled goroutine,
// the new root and everything under it would be dropped. Turning the fallback
// off on newSpan's context gives the sampler the same root it sees without
// otelc. The change stays inside newSpan: the context that Start returns is
// unchanged, and the new span still becomes the goroutine's active span.
//
//nolint:revive // a hook takes the hooked method's receiver before its context
func beforeNewSpan(ictx hook.HookContext, _ any, ctx context.Context, _ string, config *trace.SpanConfig) {
	if config == nil || !config.NewRoot() {
		return
	}
	ictx.SetParam(1, runtime.WithoutGLSFallback(ctx))
}
