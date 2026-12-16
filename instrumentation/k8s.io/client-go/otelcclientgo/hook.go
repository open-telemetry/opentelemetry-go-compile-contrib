// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8s_client_go

import (
	"context"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"k8s.io/client-go/tools/cache"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/instrumentation/k8s.io/client-go/otelcclientgo/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/k8s.io/client-go/otelcclientgo"
	instrumentationKey  = "k8s_client_go"
)

var (
	logger   = runtime.Logger()
	tracer   trace.Tracer
	initOnce sync.Once
)

// k8SClientGoEnabler controls whether library instrumentation is enabled
type k8SClientGoEnabler struct{}

func (g k8SClientGoEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var k8SEnabler = k8SClientGoEnabler{}

func initInstrumentation() {
	initOnce.Do(func() {
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		logger.Info("K8S client-go instrumentation initialized")
	})
}

func startProcessDeltasSpan(
	ictx hook.HookContext,
	handlerParamIdx int,
	handler cache.ResourceEventHandler,
	deltaCount int,
	isInInitialList bool,
) {
	if !runtime.Ready() {
		return
	}
	if !k8SEnabler.Enable() {
		logger.Debug("K8S client-go instrumentation disabled")
		return
	}
	initInstrumentation()

	objsInfo := semconv.K8SObjectsInfo{
		Count:           deltaCount,
		IsInInitialList: isInInitialList,
	}
	attrs := semconv.K8SObjectsInfoTraceAttrs(objsInfo)

	// This span covers the cache-mutation dispatch itself (Store.Update/
	// Add/Delete for this batch).
	spanName := "k8s.informer.objects.process"
	ctx, span := tracer.Start(context.Background(),
		spanName,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attrs...),
	)

	// A *sharedIndexInformer passes itself as handler here, only to fan the
	// notification out to its own listeners; each listener is already
	// wrapped individually, at AddEventHandlerWithOptions registration time
	// (see beforeAddEventHandlerWithOptions), so it must not be wrapped
	// again here. A non-shared informer (NewInformer, NewIndexerInformer,
	// ...) passes the real user handler straight into processDeltas though,
	// and never goes through AddEventHandlerWithOptions at all, so it still
	// needs wrapping here to get any k8s.informer.<kind>.* spans.
	if handler != nil {
		if _, isSharedInformer := handler.(cache.SharedInformer); !isSharedInformer {
			if _, alreadyWrapped := handler.(*k8SOtelEventHandler); !alreadyWrapped {
				ictx.SetParam(handlerParamIdx, newK8SOtelEventHandler(handler, ctx))
			}
		}
	}

	ictx.SetKeyData("span", span)
}

func beforeProcessDeltas(
	ictx hook.HookContext,
	handler cache.ResourceEventHandler,
	_ cache.Store,
	deltas cache.Deltas,
	isInInitialList bool,
) {
	startProcessDeltasSpan(ictx, 0, handler, len(deltas), isInInitialList)
}

// beforeProcessDeltasV036 matches processDeltas in k8s.io/client-go v0.36.0+,
// which prepends logger (klog.Logger) and appends keyFunc (cache.KeyFunc).
// Accepting those unused arguments as any preserves single-module
// compatibility with the go.mod minimum client-go version.
//
//nolint:revive // matches k8s.io/client-go v0.36.0+ processDeltas parameter count.
func beforeProcessDeltasV036(
	ictx hook.HookContext,
	_ any,
	handler cache.ResourceEventHandler,
	_ cache.Store,
	deltas cache.Deltas,
	isInInitialList bool,
	_ any,
) {
	startProcessDeltasSpan(ictx, 1, handler, len(deltas), isInInitialList)
}

func afterProcessDeltas(ictx hook.HookContext, err error) {
	span, ok := ictx.GetKeyData("span").(trace.Span)
	if !ok || span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("afterProcessDeltas: no span from before hook")
		return
	}
	defer span.End()

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(otelsemconv.ErrorType(err))
	}
}

func beforeProcessDeltasInBatch(
	ictx hook.HookContext,
	handler cache.ResourceEventHandler,
	_ cache.Store,
	deltas []cache.Delta,
	isInInitialList bool,
) {
	startProcessDeltasSpan(ictx, 0, handler, len(deltas), isInInitialList)
}

// beforeProcessDeltasInBatchV036 matches processDeltasInBatch in
// k8s.io/client-go v0.36.0+, which prepends logger and appends keyFunc.
//
//nolint:revive // matches k8s.io/client-go v0.36.0+ processDeltasInBatch parameter count.
func beforeProcessDeltasInBatchV036(
	ictx hook.HookContext,
	_ any,
	handler cache.ResourceEventHandler,
	_ cache.Store,
	deltas []cache.Delta,
	isInInitialList bool,
	_ any,
) {
	startProcessDeltasSpan(ictx, 1, handler, len(deltas), isInInitialList)
}

func afterProcessDeltasInBatch(ictx hook.HookContext, err error) {
	span, ok := ictx.GetKeyData("span").(trace.Span)
	if !ok || span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("afterProcessDeltasInBatch: no span from before hook")
		return
	}
	defer span.End()

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(otelsemconv.ErrorType(err))
	}
}

// beforeAddEventHandlerWithOptions wraps a caller's handler at the point
// where it actually gets registered with a *sharedIndexInformer, so the
// wrapper's OnAdd/OnUpdate/OnDelete run exactly where and when client-go
// invokes the real handler: inside that listener's own dispatch goroutine,
// not inside processDeltas/processDeltasInBatch (see beforeProcessDeltas,
// which wraps the handler directly only for non-shared informers, since
// those never reach this hook at all). AddEventHandler and
// AddEventHandlerWithResyncPeriod both delegate to AddEventHandlerWithOptions
// internally, so this one hook covers every shared-informer registration
// path. The receiver type is unexported in client-go, so it is received as
// any and otherwise unused.
func beforeAddEventHandlerWithOptions(
	ictx hook.HookContext,
	_ any,
	handler cache.ResourceEventHandler,
	_ cache.HandlerOptions,
) {
	if handler == nil {
		return
	}
	if !runtime.Ready() {
		return
	}
	if !k8SEnabler.Enable() {
		return
	}
	initInstrumentation()

	// No caller context carries meaningful tracing intent here: a listener
	// delivers this notification from its own goroutine, independently of
	// whatever happened at AddEventHandlerWithOptions registration time.
	ictx.SetParam(1, newK8SOtelEventHandler(handler, context.Background()))
}
