// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

// legacyInstrumentationNames maps instrumentation names that were accepted in
// OTEL_GO_ENABLED_INSTRUMENTATIONS and OTEL_GO_DISABLED_INSTRUMENTATIONS
// before the keys were unified onto one lowercase name per library. Each key
// is a lowercased old spelling and each value is the key the instrumentation
// declares today.
//
// Spellings that differ from the current key only by case, such as "REDIS" or
// "K8S_CLIENT_GO", need no entry because names are matched case-insensitively.
//
// The entries can be dropped one release after the rename shipped.
var legacyInstrumentationNames = map[string]string{ //nolint:gochecknoglobals // read-only table of retired spellings
	"logs/log":    "log",
	"logs/slog":   "slog",
	"logs/zap":    "zap",
	"logs/logrus": "logrus",
	"mongodb_v2":  "mongodb",
	"aws_sdk_v2":  "aws",
}

// canonicalInstrumentationName returns the current key for a lowercased
// instrumentation name taken from user configuration.
func canonicalInstrumentationName(name string) string {
	if current, ok := legacyInstrumentationNames[name]; ok {
		return current
	}
	return name
}
