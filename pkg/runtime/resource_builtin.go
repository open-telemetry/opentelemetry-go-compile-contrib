// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"strings"

	"go.opentelemetry.io/otel/sdk/resource"
)

const disabledResourceDetectorsKey = "OTEL_GO_DISABLED_RESOURCE_DETECTORS"

// builtinDetector is an SDK resource detector that
// OTEL_GO_DISABLED_RESOURCE_DETECTORS can turn off.
type builtinDetector struct {
	// key is the one attribute the detector sets.
	key    string
	option resource.Option
}

// builtinDetectors returns the detectors behind resource.WithProcess, WithOS,
// WithContainer and WithHost, one per attribute. The telemetry SDK and service
// detectors are not listed because they cannot be turned off.
func builtinDetectors() []builtinDetector {
	return []builtinDetector{
		{key: "process.pid", option: resource.WithProcessPID()},
		{key: "process.executable.name", option: resource.WithProcessExecutableName()},
		{key: "process.executable.path", option: resource.WithProcessExecutablePath()},
		{key: "process.command_args", option: resource.WithProcessCommandArgs()},
		{key: "process.owner", option: resource.WithProcessOwner()},
		{key: "process.runtime.name", option: resource.WithProcessRuntimeName()},
		{key: "process.runtime.version", option: resource.WithProcessRuntimeVersion()},
		{key: "process.runtime.description", option: resource.WithProcessRuntimeDescription()},
		{key: "os.type", option: resource.WithOSType()},
		{key: "os.description", option: resource.WithOSDescription()},
		{key: "container.id", option: resource.WithContainerID()},
		{key: "host.name", option: resource.WithHost()},
	}
}

// matches reports whether name selects d. A name is either the attribute key
// ("process.pid") or the detector name, which is the part of the key before
// the first dot ("process").
func (d builtinDetector) matches(name string) bool {
	detector, _, _ := strings.Cut(d.key, ".")
	return name == d.key || name == detector
}

// builtinResourceOptions returns the options for the built-in detectors that
// disabledList, a comma-separated list of names, does not turn off. A detector
// that is turned off never runs, so the value it would report is never read.
// Names are matched case-insensitively. An unknown name is logged and ignored.
func builtinResourceOptions(disabledList string) []resource.Option {
	detectors := builtinDetectors()
	disabled := make([]bool, len(detectors))
	for item := range strings.SplitSeq(disabledList, ",") {
		name := strings.ToLower(strings.TrimSpace(item))
		if name == "" {
			continue
		}
		known := false
		for i, d := range detectors {
			if d.matches(name) {
				disabled[i] = true
				known = true
			}
		}
		if !known {
			Logger().Warn("unknown name in "+disabledResourceDetectorsKey+", ignoring it", "name", name)
		}
	}

	options := make([]resource.Option, 0, len(detectors))
	for i, d := range detectors {
		if !disabled[i] {
			options = append(options, d.option)
		}
	}
	return options
}
