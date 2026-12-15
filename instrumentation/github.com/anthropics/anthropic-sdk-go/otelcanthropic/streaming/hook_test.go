// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package streaming

import (
	"testing"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/stretchr/testify/assert"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	anthropic "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic"
)

func TestBeforeNewStreaming(t *testing.T) {
	// otelc remembers for the whole process that it turned the SDK's spans off,
	// so the case where the user did it has to run first.
	for _, tc := range []struct {
		name            string
		instrumentation string // OTEL_GO_*_INSTRUMENTATIONS variable to set
		sdkEnv          string // ANTHROPIC_OPEN_TELEMETRY when the client is created
		wantOpts        int    // options at optsIndex; 0 = left alone
	}{
		{"user_disabled_sdk_tracing", "OTEL_GO_ENABLED_INSTRUMENTATIONS", "false", 0},
		{"otelc_disabled_sdk_tracing", "OTEL_GO_ENABLED_INSTRUMENTATIONS", "", 2},
		{"instrumentation_disabled", "OTEL_GO_DISABLED_INSTRUMENTATIONS", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.instrumentation, "ANTHROPIC")
			t.Setenv("ANTHROPIC_OPEN_TELEMETRY", tc.sdkEnv)
			anthropic.BeforeNewClient(hooktest.NewMockHookContext())

			userOpt := option.WithMaxRetries(0)
			for name, before := range map[string]func(*hooktest.MockHookContext){
				"messages": func(ictx *hooktest.MockHookContext) {
					BeforeNewStreaming(ictx, nil, nil, nil, userOpt)
				},
				"beta_messages": func(ictx *hooktest.MockHookContext) {
					BeforeBetaNewStreaming(ictx, nil, nil, nil, userOpt)
				},
			} {
				ictx := hooktest.NewMockHookContext()
				before(ictx)
				opts, _ := ictx.GetParam(optsIndex).([]option.RequestOption)
				assert.Len(t, opts, tc.wantOpts, name)
			}
		})
	}
}
