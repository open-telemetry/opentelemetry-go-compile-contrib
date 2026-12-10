// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetLogger(t *testing.T) {
	logger1 := Logger()
	require.NotNil(t, logger1)

	// Should return the same instance (singleton)
	logger2 := Logger()
	assert.Equal(t, logger1, logger2)
}

func TestLogDebugUsesCurrentLogger(t *testing.T) {
	var buf bytes.Buffer
	origLogger := logger
	t.Cleanup(func() { logger = origLogger })
	logger = slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	LogDebug("span stack at capacity", "limit", 2)

	assert.Contains(t, buf.String(), `"msg":"span stack at capacity"`)
	assert.Contains(t, buf.String(), `"limit":2`)
}

func TestInstrumented(t *testing.T) {
	tests := []struct {
		name                string
		enabledList         string
		disabledList        string
		instrumentationName string
		expected            bool
	}{
		{
			name:                "default enabled",
			enabledList:         "",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            true,
		},
		{
			name:                "explicitly enabled",
			enabledList:         "nethttp,grpc",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            true,
		},
		{
			name:                "not in enabled list",
			enabledList:         "grpc",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            false,
		},
		{
			name:                "explicitly disabled",
			enabledList:         "",
			disabledList:        "nethttp",
			instrumentationName: "nethttp",
			expected:            false,
		},
		{
			name:                "enabled then disabled",
			enabledList:         "nethttp,grpc",
			disabledList:        "nethttp",
			instrumentationName: "nethttp",
			expected:            false,
		},
		{
			name:                "case insensitive",
			enabledList:         "NETHTTP,GRPC",
			disabledList:        "",
			instrumentationName: "NetHTTP",
			expected:            true,
		},
		{
			name:                "with spaces",
			enabledList:         " nethttp , grpc ",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            true,
		},
		{
			name:                "whitespace-only enabled list behaves like unset",
			enabledList:         "   ",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            true,
		},
		{
			name:                "commas-only enabled list behaves like unset",
			enabledList:         ",, ,",
			disabledList:        "",
			instrumentationName: "nethttp",
			expected:            true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", tt.enabledList)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", tt.disabledList)

			result := Instrumented(tt.instrumentationName)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestInstrumented_LegacyNames(t *testing.T) {
	tests := []struct {
		name     string
		enabled  string
		disabled string
		key      string
		want     bool
	}{
		{name: "namespaced log key disables log", disabled: "logs/log", key: "log", want: false},
		{name: "namespaced slog key disables slog", disabled: "logs/slog", key: "slog", want: false},
		{name: "namespaced zap key disables zap", disabled: "logs/zap", key: "zap", want: false},
		{name: "namespaced logrus key disables logrus", disabled: "logs/logrus", key: "logrus", want: false},
		{name: "namespaced name is case insensitive", disabled: "LOGS/LOGRUS", key: "logrus", want: false},
		{name: "plain logrus disables logrus", disabled: "logrus", key: "logrus", want: false},
		{name: "mongodb disables both drivers", disabled: "mongodb", key: "mongodb", want: false},
		{name: "old mongo v2 spelling disables the shared key", disabled: "MONGODB_V2", key: "mongodb", want: false},
		{name: "old aws spelling disables aws", disabled: "AWS_SDK_V2", key: "aws", want: false},
		{name: "aws disables aws", disabled: "aws", key: "aws", want: false},
		{name: "old spelling in the enabled list enables the key", enabled: "logs/logrus", key: "logrus", want: true},
		{name: "old spelling in the enabled list leaves others off", enabled: "logs/logrus", key: "slog", want: false},
		{name: "old mongo v2 spelling enables the shared key", enabled: "mongodb_v2", key: "mongodb", want: true},
		{
			name:     "old and new spelling together",
			enabled:  "logs/slog,logrus",
			disabled: "logs/slog",
			key:      "slog",
			want:     false,
		},
		{name: "unrelated name is untouched", disabled: "logs/logrus", key: "redis", want: true},
		{name: "old spelling is not a key", disabled: "logrus", key: "logs/logrus", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", tt.enabled)
			t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", tt.disabled)

			assert.Equal(t, tt.want, Instrumented(tt.key))
		})
	}
}

func TestLegacyInstrumentationNamesAreLowercase(t *testing.T) {
	for old, current := range legacyInstrumentationNames {
		assert.Equal(t, strings.ToLower(old), old, "old spelling %q must be lowercase", old)
		assert.Equal(t, strings.ToLower(current), current, "key %q must be lowercase", current)
		assert.NotContains(t, current, "/", "key %q must not contain a slash", current)
		_, chained := legacyInstrumentationNames[current]
		assert.False(t, chained, "key %q must not itself be an old spelling", current)
	}
}

func TestInstrumented_OTelSDKDisabled(t *testing.T) {
	tests := []struct {
		value    string
		expected bool // expected value of Instrumented() (false when disabled, true when enabled)
	}{
		// Mixed-case true (should disable)
		{"true", false},
		{"TRUE", false},
		{"True", false},
		{"tRue", false},

		// Surrounding whitespace (should NOT disable, consistent with SetupOTelSDK and OTel spec)
		{" true ", true},
		{"true ", true},
		{" true", true},

		// Invalid/other values (should NOT disable)
		{"false", true},
		{"1", true},
		{"yes", true},
		{"0", true},
		{"invalid", true},
	}

	for _, tt := range tests {
		t.Run("OTEL_SDK_DISABLED="+tt.value, func(t *testing.T) {
			t.Setenv("OTEL_SDK_DISABLED", tt.value)
			assert.Equal(t, tt.expected, Instrumented("nethttp"))
			assert.Equal(t, tt.expected, Instrumented("grpc"))
		})
	}
}

func BenchmarkInstrumented(b *testing.B) {
	b.Run("unset", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = Instrumented("nethttp")
		}
	})

	b.Run("disabled-list", func(b *testing.B) {
		b.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "grpc,gin")
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = Instrumented("nethttp")
		}
	})

	b.Run("configured-list", func(b *testing.B) {
		b.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp,grpc,gin,redis,mongodb,kafka")
		b.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "grpc,gin")
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = Instrumented("nethttp")
		}
	})
}
