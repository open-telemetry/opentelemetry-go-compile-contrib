// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

const semaphoreScope = "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/semaphore/otelsemaphore"

func TestSemaphoreClient(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "semaphoreclient", "go", "build", "-a")

	newFixture := func(t *testing.T) *testutil.TestFixture {
		t.Helper()
		f := testutil.NewTestFixture(t, testutil.WithoutCollector())
		f.SetEnv("OTEL_METRICS_EXPORTER", "console")
		f.SetEnv("OTEL_METRIC_EXPORT_INTERVAL", "60000")
		f.SetEnv("OTEL_TRACES_EXPORTER", "none")
		f.SetEnv("OTEL_LOGS_EXPORTER", "none")
		return f
	}

	t.Run("records the acquire wait metric", func(t *testing.T) {
		f := newFixture(t)
		f.SetEnv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "semaphore")

		output := f.Run("semaphoreclient")
		require.Contains(t, output, "semaphore operations completed successfully")
		require.Contains(t, output, semaphoreScope)
		require.Contains(t, output, `"Name":"semaphore.acquire.wait"`)
		require.Contains(t, output,
			`"Key":"semaphore.acquire.outcome","Value":{"Type":"STRING","Value":"success"}`)
		require.Contains(t, output,
			`"Key":"semaphore.acquire.outcome","Value":{"Type":"STRING","Value":"failure"}`)
	})

	t.Run("records nothing when disabled", func(t *testing.T) {
		f := newFixture(t)
		f.SetEnv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "another-instrumentation")

		output := f.Run("semaphoreclient")
		require.Contains(t, output, "semaphore operations completed successfully")
		require.NotContains(t, output, "semaphore.acquire.wait")
	})
}
