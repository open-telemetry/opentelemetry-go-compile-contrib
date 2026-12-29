// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package zap

import (
	"go.uber.org/zap/zapcore"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationKey = "zap"
	traceIDKey         = "trace_id"
	spanIDKey          = "span_id"
	fieldsParamIndex   = 1
	maxIDFields        = 2 // trace_id and span_id
)

type logEnabler struct{}

func (l logEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = logEnabler{}

func stringField(key, val string) zapcore.Field {
	return zapcore.Field{Key: key, Type: zapcore.StringType, String: val}
}

func BeforeCheckedEntryWrite(ictx hook.HookContext, ce *zapcore.CheckedEntry, fields ...zapcore.Field) {
	if !enabler.Enable() || ce == nil {
		return
	}

	traceID, spanID := runtime.GetTraceAndSpanID()
	if traceID == "" {
		return
	}

	// The ids go before the caller's fields: zap.Namespace nests every field
	// after it, so ids at the end would not be at the top level of the entry.
	out := make([]zapcore.Field, 0, len(fields)+maxIDFields)
	out = append(out, stringField(traceIDKey, traceID))
	if spanID != "" {
		out = append(out, stringField(spanIDKey, spanID))
	}
	ictx.SetParam(fieldsParamIndex, append(out, fields...))
}
