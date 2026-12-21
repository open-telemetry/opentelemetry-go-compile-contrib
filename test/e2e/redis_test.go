//go:build e2e

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/redis"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

// TestRedis verifies go-redis client spans against a real Redis server
// (testcontainers), exercising real TCP connection handling and server
// metadata rather than the in-process miniredis fake.
func TestRedis(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("redis testcontainer not supported on windows")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)

	addr := startRedisContainer(t)

	f := testutil.NewTestFixture(t)
	out := f.BuildAndRun("redisclient", "-addr="+addr)
	require.Contains(t, out, "testvalue")

	traces := f.Traces()
	testutil.RequireNoDanglingParents(t, traces)

	expected := []struct {
		op    string
		query string
	}{
		{op: "set", query: "set testkey ?"},
		{op: "get", query: "get testkey"},
		{op: "get", query: "get connkey"},
		{op: "del", query: "del testkey"},
	}

	for _, tc := range expected {
		span := testutil.RequireSpan(t, traces,
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", tc.op),
			testutil.HasAttribute("db.query.text", tc.query),
		)
		require.Equal(t, tc.op, span.Name())
		require.NotEqual(t, ptrace.StatusCodeError, span.Status().Code())
		testutil.RequireRedisClientSemconv(t, span, tc.op, addr, tc.query)
	}
}

func startRedisContainer(t *testing.T) string {
	t.Helper()

	ctr, err := redis.Run(t.Context(), "redis:7-alpine")
	require.NoError(t, err)
	testcontainers.CleanupContainer(t, ctr)

	addr, err := ctr.Endpoint(t.Context(), "")
	require.NoError(t, err)

	return addr
}
