// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package streaming holds the hooks for the streaming calls of
// anthropic-sdk-go v1.81.0+. It is separate from otelcanthropic because
// option.WithOpenTelemetryTraces does not exist in older SDK versions, which
// otelcanthropic still has to compile against.
package streaming

import (
	"github.com/anthropics/anthropic-sdk-go/option"

	"go.opentelemetry.io/otelc/pkg/hook"

	anthropic "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic"
)

// optsIndex is the position of the variadic options in
// (*MessageService).NewStreaming and (*BetaMessageService).NewStreaming,
// counting the receiver as parameter 0.
const optsIndex = 3

// BeforeNewStreaming is injected into (*MessageService).NewStreaming. The
// middleware passes streaming requests through without a span, and otelc turns
// the SDK's own spans off for the whole process, so a streaming call would
// otherwise emit no span at all. Turning the SDK's spans back on for this call
// only lets the SDK trace it.
func BeforeNewStreaming(
	ictx hook.HookContext,
	_ any, // *anthropic.MessageService
	_ any, // context.Context
	_ any, // anthropic.MessageNewParams
	opts ...option.RequestOption,
) {
	enableSDKTracing(ictx, opts)
}

// BeforeBetaNewStreaming does the same for (*BetaMessageService).NewStreaming.
func BeforeBetaNewStreaming(
	ictx hook.HookContext,
	_ any, // *anthropic.BetaMessageService
	_ any, // context.Context
	_ any, // anthropic.BetaMessageNewParams
	opts ...option.RequestOption,
) {
	enableSDKTracing(ictx, opts)
}

func enableSDKTracing(ictx hook.HookContext, opts []option.RequestOption) {
	// Only undo what otelc did.
	if !anthropic.SDKTracingDisabledByOtelc() {
		return
	}
	// Prepend, so an option the caller passes to this call still wins.
	newOpts := make([]option.RequestOption, 0, len(opts)+1)
	newOpts = append(newOpts, option.WithOpenTelemetryTraces(true))
	newOpts = append(newOpts, opts...)
	ictx.SetParam(optsIndex, newOpts)
}
