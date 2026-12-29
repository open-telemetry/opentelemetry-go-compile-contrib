// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

const singleflightScope = "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/singleflight/otelcsingleflight"

func TestSingleflightClient(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "singleflightclient", "go", "build", "-a")

	newFixture := func(t *testing.T) *testutil.TestFixture {
		t.Helper()
		f := testutil.NewTestFixture(t, testutil.WithoutCollector())
		f.SetEnv("OTEL_METRICS_EXPORTER", "console")
		f.SetEnv("OTEL_METRIC_EXPORT_INTERVAL", "60000")
		f.SetEnv("OTEL_TRACES_EXPORTER", "none")
		f.SetEnv("OTEL_LOGS_EXPORTER", "none")
		return f
	}

	t.Run("records call and execution metrics", func(t *testing.T) {
		f := newFixture(t)
		f.SetEnv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "singleflight")

		output := f.Run("singleflightclient")
		require.Contains(t, output, "singleflight operations completed successfully")
		require.Contains(t, output, singleflightScope)
		require.Contains(t, output, `"Name":"singleflight.total.calls"`)
		require.Contains(t, output, `"Name":"singleflight.total.executions"`)
		require.Contains(t, output,
			`"Key":"error.type","Value":{"Type":"STRING","Value":"*errors.errorString"}`)
	})

	t.Run("records nothing when disabled", func(t *testing.T) {
		f := newFixture(t)
		f.SetEnv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "another-instrumentation")

		output := f.Run("singleflightclient")
		require.Contains(t, output, "singleflight operations completed successfully")
		require.NotContains(t, output, "singleflight.total.calls")
		require.NotContains(t, output, "singleflight.total.executions")
	})
}
