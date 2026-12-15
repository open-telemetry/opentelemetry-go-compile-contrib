// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/anthropics/anthropic-sdk-go/option"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic"
	instrumentationKey  = "anthropic"
	// sdkOpenTelemetryEnv is the environment variable checked by
	// anthropic-sdk-go v1.81.0+ to toggle its built-in OpenTelemetry tracing.
	sdkOpenTelemetryEnv = "ANTHROPIC_OPEN_TELEMETRY"
)

var (
	logger            = runtime.Logger()
	tracer            trace.Tracer
	operationDuration metric.Float64Histogram
	initOnce          sync.Once
	envMu             sync.Mutex
	// sdkTracingDisabledByOtelc reports whether disableSDKOpenTelemetry set
	// ANTHROPIC_OPEN_TELEMETRY=false, as opposed to the user setting it.
	sdkTracingDisabledByOtelc atomic.Bool //nolint:gochecknoglobals // mirrors the process-wide environment variable
)

type anthropicEnabler struct{}

func (a anthropicEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = anthropicEnabler{}

func initInstrumentation() {
	initOnce.Do(func() {
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(runtime.ModuleVersion()),
		)

		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		var err error
		operationDuration, err = meter.Float64Histogram(
			"gen_ai.client.operation.duration",
			metric.WithDescription("Duration of GenAI client operations."),
			metric.WithUnit("s"),
		)
		if err != nil {
			logger.Error("failed to create gen_ai.client.operation.duration histogram", "error", err)
		}

		logger.Info("Anthropic instrumentation initialized")
	})
}

// disableSDKOpenTelemetry sets ANTHROPIC_OPEN_TELEMETRY=false when the
// variable is not already set, preventing anthropic-sdk-go v1.81.0+ from
// emitting duplicate spans alongside otelc's GenAI instrumentation.
func disableSDKOpenTelemetry() {
	envMu.Lock()
	defer envMu.Unlock()
	if os.Getenv(sdkOpenTelemetryEnv) == "" {
		if err := os.Setenv(sdkOpenTelemetryEnv, "false"); err != nil {
			logger.Error("failed to set "+sdkOpenTelemetryEnv, "error", err)
			return
		}
		sdkTracingDisabledByOtelc.Store(true)
	}
}

// SDKTracingDisabledByOtelc reports whether otelc's instrumentation is on and
// turned the SDK's own spans off. It is false when the user turned them off.
func SDKTracingDisabledByOtelc() bool {
	return enabler.Enable() && sdkTracingDisabledByOtelc.Load()
}

// BeforeNewClientPreV1_81 is injected into NewClient for anthropic-sdk-go
// versions < v1.81.0. These earlier versions do not support built-in
// OpenTelemetry tracing, so otelc's middleware is injected unconditionally
// without checking ANTHROPIC_OPEN_TELEMETRY.
func BeforeNewClientPreV1_81(ictx hook.HookContext, opts ...option.RequestOption) {
	if !enabler.Enable() {
		return
	}

	newOpts := make([]option.RequestOption, 0, len(opts)+1)
	//nolint:bodyclose // returns middleware func
	newOpts = append(newOpts, option.WithMiddleware(OtelMiddleware()))
	newOpts = append(newOpts, opts...)
	ictx.SetParam(0, newOpts)
}

func BeforeNewClient(ictx hook.HookContext, opts ...option.RequestOption) {
	if !enabler.Enable() {
		return
	}
	// If the user explicitly opted into the SDK's built-in tracing,
	// skip otelc's middleware to avoid emitting duplicate spans.
	// In anthropic-sdk-go, any value other than "false" enables tracing.
	if v := os.Getenv(sdkOpenTelemetryEnv); v != "" && !strings.EqualFold(v, "false") {
		return
	}
	disableSDKOpenTelemetry()

	// The middleware initializes the instrumentation, so a client created during
	// package initialization keeps it.
	newOpts := make([]option.RequestOption, 0, len(opts)+1)
	//nolint:bodyclose // returns middleware func
	newOpts = append(newOpts, option.WithMiddleware(OtelMiddleware()))
	newOpts = append(newOpts, opts...)
	ictx.SetParam(0, newOpts)
}
