// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package anthropic

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func TestBeforeNewClient_Disabled(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "")
	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	assert.Equal(t, 0, ictx.GetParamCount())
	assert.Empty(t, os.Getenv(sdkOpenTelemetryEnv))
}

func TestBeforeNewClient_Enabled(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "")
	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	// Should have set param 0 with middleware options and disabled SDK built-in tracing
	assert.Greater(t, ictx.GetParamCount(), 0)
	assert.Equal(t, "false", os.Getenv(sdkOpenTelemetryEnv))

	// Subsequent NewClient calls in the same process must still inject middleware
	ictx2 := hooktest.NewMockHookContext()
	BeforeNewClient(ictx2)
	assert.Greater(t, ictx2.GetParamCount(), 0)
	assert.Equal(t, "false", os.Getenv(sdkOpenTelemetryEnv))
}

func TestBeforeNewClient_SDKOpenTelemetryExplicitlyEnabled(t *testing.T) {
	for _, envVal := range []string{"true", "1", "yes"} {
		t.Run(envVal, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
			t.Setenv(sdkOpenTelemetryEnv, envVal)
			ictx := hooktest.NewMockHookContext()
			BeforeNewClient(ictx)
			assert.Equal(t, 0, ictx.GetParamCount())
			assert.Equal(t, envVal, os.Getenv(sdkOpenTelemetryEnv))
		})
	}
}

func TestBeforeNewClient_SDKOpenTelemetryExplicitlyDisabled(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "false")
	ictx := hooktest.NewMockHookContext()
	BeforeNewClient(ictx)
	assert.Greater(t, ictx.GetParamCount(), 0)
	assert.Equal(t, "false", os.Getenv(sdkOpenTelemetryEnv))
}

func TestBeforeNewClientPreV1_81_Disabled(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "ANTHROPIC")
	t.Setenv(sdkOpenTelemetryEnv, "true")
	ictx := hooktest.NewMockHookContext()
	BeforeNewClientPreV1_81(ictx)
	assert.Equal(t, 0, ictx.GetParamCount())
}

func TestBeforeNewClientPreV1_81_Enabled(t *testing.T) {
	for _, envVal := range []string{"", "true", "1", "false"} {
		t.Run("env_"+envVal, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "ANTHROPIC")
			t.Setenv(sdkOpenTelemetryEnv, envVal)
			ictx := hooktest.NewMockHookContext()
			BeforeNewClientPreV1_81(ictx)
			// Must inject middleware unconditionally regardless of ANTHROPIC_OPEN_TELEMETRY
			assert.Positive(t, ictx.GetParamCount())
			// Must not modify the environment variable
			assert.Equal(t, envVal, os.Getenv(sdkOpenTelemetryEnv))
		})
	}
}

func TestDisableSDKOpenTelemetry_RecordsWhoDisabled(t *testing.T) {
	// Other tests create clients, which sets the flag for the whole process.
	sdkTracingDisabledByOtelc.Store(false)
	t.Cleanup(func() { sdkTracingDisabledByOtelc.Store(false) })

	t.Setenv(sdkOpenTelemetryEnv, "false")
	disableSDKOpenTelemetry()
	assert.False(t, sdkTracingDisabledByOtelc.Load(), "a user-set value must not be claimed by otelc")

	t.Setenv(sdkOpenTelemetryEnv, "")
	disableSDKOpenTelemetry()
	assert.True(t, sdkTracingDisabledByOtelc.Load())
}
