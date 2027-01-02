// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/resource"
)

func resourceKeys(res *resource.Resource) []string {
	keys := make([]string, 0, res.Len())
	for _, kv := range res.Attributes() {
		keys = append(keys, string(kv.Key))
	}
	return keys
}

// newResourceWithDisabled builds the resource with
// OTEL_GO_DISABLED_RESOURCE_DETECTORS set to disabledList.
func newResourceWithDisabled(t *testing.T, disabledList string) *resource.Resource {
	t.Helper()
	t.Setenv(disabledResourceDetectorsKey, disabledList)
	return newResource(t.Context())
}

// TestBuiltinResourceOptionsDefault guards against the SDK adding an attribute
// to one of its detector groups that builtinDetectors does not list.
func TestBuiltinResourceOptionsDefault(t *testing.T) {
	logs := captureLogs(t)

	want, wantErr := resource.New(t.Context(),
		resource.WithProcess(),
		resource.WithOS(),
		resource.WithContainer(),
		resource.WithHost(),
	)
	got, gotErr := resource.New(t.Context(), builtinResourceOptions("")...)

	assert.Equal(t, want.Attributes(), got.Attributes())
	assert.Equal(t, want.SchemaURL(), got.SchemaURL())
	assert.Equal(t, wantErr, gotErr)
	assert.Empty(t, logs.String())
}

func TestBuiltinDetectorKeys(t *testing.T) {
	for _, d := range builtinDetectors() {
		t.Run(d.key, func(t *testing.T) {
			res, err := resource.New(t.Context(), d.option)
			if err != nil || res.Len() == 0 {
				t.Skipf("%s is not available in this environment: %v", d.key, err)
			}
			assert.Equal(t, []string{d.key}, resourceKeys(res), "key must name the one attribute the option sets")
		})
	}
}

func TestBuiltinResourceOptionsDisabled(t *testing.T) {
	all := make([]string, 0, len(builtinDetectors()))
	for _, d := range builtinDetectors() {
		all = append(all, d.key)
	}

	tests := []struct {
		name         string
		disabledList string
		disabled     []string
	}{
		{name: "host", disabledList: "host", disabled: []string{"host.name"}},
		{name: "container", disabledList: "container", disabled: []string{"container.id"}},
		{name: "os", disabledList: "os", disabled: []string{"os.type", "os.description"}},
		{name: "process", disabledList: "process", disabled: []string{
			"process.pid", "process.executable.name", "process.executable.path", "process.command_args",
			"process.owner", "process.runtime.name", "process.runtime.version", "process.runtime.description",
		}},
		{name: "single attribute", disabledList: "process.command_args", disabled: []string{"process.command_args"}},
		{
			name:         "detector and attribute",
			disabledList: "host,process.command_args",
			disabled:     []string{"host.name", "process.command_args"},
		},
		{name: "every detector", disabledList: "process,os,container,host", disabled: all},
		{
			name:         "mixed case and spaces",
			disabledList: " Host , PROCESS.Command_Args ",
			disabled:     []string{"host.name", "process.command_args"},
		},
		{name: "empty entries", disabledList: ",, host,", disabled: []string{"host.name"}},
		{name: "only separators", disabledList: " , ,"},
		{
			name:         "overlapping and repeated names",
			disabledList: "os,os.type,os",
			disabled:     []string{"os.type", "os.description"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs := captureLogs(t)

			// container.id and process.owner are not detected everywhere, so
			// check the number of options as well as the attributes.
			options := builtinResourceOptions(tt.disabledList)
			assert.Len(t, options, len(all)-len(tt.disabled))

			defaults, _ := resource.New(t.Context(), builtinResourceOptions("")...)
			var want []string
			for _, key := range resourceKeys(defaults) {
				if !slices.Contains(tt.disabled, key) {
					want = append(want, key)
				}
			}
			res, _ := resource.New(t.Context(), options...)
			assert.ElementsMatch(t, want, resourceKeys(res))
			assert.Empty(t, logs.String(), "known names must not be reported")
		})
	}
}

func TestBuiltinResourceOptionsUnknownName(t *testing.T) {
	// A part of a key that is not the detector name is unknown too, as are the
	// detectors that cannot be turned off.
	for _, name := range []string{"hosts", "process.runtime", "process.command.args", "service", "telemetry.sdk"} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)

			options := builtinResourceOptions(name + ",host")

			assert.Len(t, options, len(builtinDetectors())-1, "only host is turned off")
			assert.Contains(t, logs.String(), "unknown name in OTEL_GO_DISABLED_RESOURCE_DETECTORS")
			assert.Contains(t, logs.String(), `"name":"`+name+`"`)
		})
	}
}

func TestNewResourceDisabledDetectors(t *testing.T) {
	resetResourceDetectors(t)
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")

	before := resourceKeys(newResourceWithDisabled(t, ""))
	require.Contains(t, before, "host.name")
	require.Contains(t, before, "process.command_args")

	after := resourceKeys(newResourceWithDisabled(t, "host,process.command_args"))
	assert.NotContains(t, after, "host.name")
	assert.NotContains(t, after, "process.command_args")
	assert.Contains(t, after, "process.pid", "the other process attributes are kept")
	assert.Len(t, after, len(before)-2)
}

func TestNewResourceAllDetectorsDisabled(t *testing.T) {
	resetResourceDetectors(t)
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_SERVICE_NAME", "")

	res := newResourceWithDisabled(t, "process,os,container,host")

	assert.ElementsMatch(t, []string{
		"service.instance.id",
		"service.name",
		"telemetry.sdk.language",
		"telemetry.sdk.name",
		"telemetry.sdk.version",
	}, resourceKeys(res), "the telemetry SDK and service attributes cannot be turned off")
	assert.True(t, strings.HasPrefix(resourceValue(t, res, "service.name"), "unknown_service:"))
}

func TestNewResourceDisabledDetectorKeepsOtherSources(t *testing.T) {
	t.Run("registered detector", func(t *testing.T) {
		resetResourceDetectors(t)
		t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
		require.True(t, RegisterResourceDetector("node", staticDetector(
			attribute.String("host.name", "from-detector"),
		)))

		res := newResourceWithDisabled(t, "host")

		assert.Equal(t, "from-detector", resourceValue(t, res, "host.name"))
	})

	t.Run("environment", func(t *testing.T) {
		resetResourceDetectors(t)
		t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "host.name=from-env")

		res := newResourceWithDisabled(t, "host")

		assert.Equal(t, "from-env", resourceValue(t, res, "host.name"))
	})
}
