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
	// hasSDKOpenTelemetry reports whether NewClient ran on an SDK version with
	// built-in OpenTelemetry support (v1.81.0+).
	hasSDKOpenTelemetry atomic.Bool //nolint:gochecknoglobals // mirrors the process-wide SDK capability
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

// sdkNativeTracingActive reports whether the SDK's built-in OpenTelemetry
// tracing (v1.81.0+) was explicitly enabled by the user.
func sdkNativeTracingActive() bool {
	if !hasSDKOpenTelemetry.Load() {
		return false
	}
	v := os.Getenv(sdkOpenTelemetryEnv)
	return v != "" && !strings.EqualFold(v, "false")
}

func BeforeNewClient(ictx hook.HookContext, opts ...option.RequestOption) {
	if !enabler.Enable() {
		return
	}
	hasSDKOpenTelemetry.Store(true)
	// If the user explicitly opted into the SDK's built-in tracing,
	// skip disabling it so the SDK emits its own spans instead of otelc.
	// In anthropic-sdk-go, any value other than "false" enables tracing.
	if v := os.Getenv(sdkOpenTelemetryEnv); v != "" && !strings.EqualFold(v, "false") {
		return
	}
	disableSDKOpenTelemetry()
}
