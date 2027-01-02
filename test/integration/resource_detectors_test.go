// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

// TestDisabledResourceDetectors runs an app with a password on its command line,
// which the process resource detector reports in process.command_args.
func TestDisabledResourceDetectors(t *testing.T) {
	// Built once, so the subtests also verify that the variable works without
	// rebuilding the instrumented binary. Not parallel: other tests build
	// dbclient in the same directory.
	testutil.Build(t, "", "dbclient", "go", "build", "-a", "-trimpath")

	const password = "s3cr3t-pa55"

	// run returns the resource attributes of the exported span and the whole
	// trace export as JSON.
	run := func(t *testing.T, disabledDetectors string) (map[string]any, string) {
		t.Helper()
		f := testutil.NewTestFixture(t)
		f.SetEnv("OTEL_RESOURCE_ATTRIBUTES", "")
		f.SetEnv("OTEL_GO_DISABLED_RESOURCE_DETECTORS", disabledDetectors)

		f.Run("dbclient", "-op=ping", "-dsn=user:"+password+"@tcp(127.0.0.1:3306)/testdb")

		f.RequireSingleSpan()
		traces := f.Traces()
		require.Equal(t, 1, traces.ResourceSpans().Len())
		export, err := (&ptrace.JSONMarshaler{}).MarshalTraces(traces)
		require.NoError(t, err)
		return traces.ResourceSpans().At(0).Resource().Attributes().AsRaw(), string(export)
	}

	t.Run("Default", func(t *testing.T) {
		attrs, export := run(t, "")

		require.Contains(t, attrs, "host.name")
		require.Contains(t, attrs, "process.command_args")
		require.Contains(t, export, password, "the command line is exported by default")
	})

	t.Run("Disabled", func(t *testing.T) {
		attrs, export := run(t, "host,process.command_args")

		require.NotContains(t, attrs, "host.name")
		require.NotContains(t, attrs, "process.command_args")
		require.NotContains(t, export, password, "the command line must not leave the process")

		require.Contains(t, attrs, "process.pid", "the other process attributes are kept")
		require.Equal(t, "test-service", attrs["service.name"])
		require.Equal(t, "go", attrs["telemetry.sdk.language"])
	})
}
