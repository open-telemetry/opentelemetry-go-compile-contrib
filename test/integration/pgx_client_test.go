// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

const (
	pgxScope = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/jackc/pgx/v5/otelcpgx"
	sqlScope = "go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql"
)

func TestPGXClient(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "pgxclient", "go", "build", "-a")

	if runtime.GOOS == "windows" {
		t.Skip("postgres testcontainer not supported on windows")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)

	host, port := startPostgresContainer(t)
	connStr := fmt.Sprintf("postgres://otelc:otelc@%s:%d/testdb?sslmode=disable", host, port)

	t.Run("Connect", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		output := f.Run("pgxclient", "-mode=connect", "-conn="+connStr)
		require.Contains(t, output, "pgx.Connect successful")

		spans := pgxSpans(f.Traces())
		require.NotEmpty(t, spans)

		querySpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "SELECT"),
		)
		require.Equal(t, ptrace.SpanKindClient, querySpan.Kind())
		testutil.RequireAttribute(t, querySpan, "db.system.name", "postgresql")
		testutil.RequireAttribute(t, querySpan, "db.namespace", "testdb")
		testutil.RequireAttribute(t, querySpan, "server.address", host)
		testutil.RequireAttribute(t, querySpan, "server.port", int64(port))
	})

	t.Run("Pool", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		output := f.Run("pgxclient", "-mode=pool", "-conn="+connStr)
		require.Contains(t, output, "pgxpool.NewWithConfig successful")

		spans := pgxSpans(f.Traces())
		require.NotEmpty(t, spans)

		querySpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "SELECT"),
		)
		require.Equal(t, ptrace.SpanKindClient, querySpan.Kind())
		testutil.RequireAttribute(t, querySpan, "db.system.name", "postgresql")
		testutil.RequireAttribute(t, querySpan, "db.namespace", "testdb")
		testutil.RequireAttribute(t, querySpan, "server.address", host)
		testutil.RequireAttribute(t, querySpan, "server.port", int64(port))
	})

	t.Run("StdlibNoDuplicateSpans", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		output := f.Run("pgxclient", "-mode=stdlib", "-conn="+connStr)
		require.Contains(t, output, "database/sql pgx/v5/stdlib successful")

		// Calls made through database/sql + pgx/v5/stdlib must produce otelcsql spans
		// and suppress duplicate nested otelcpgx spans.
		require.Empty(t, spansByScope(f.Traces(), pgxScope))
		require.NotEmpty(t, spansByScope(f.Traces(), sqlScope))
	})
}

func startPostgresContainer(t *testing.T) (string, int) {
	t.Helper()

	ctr, err := testcontainers.Run(t.Context(), "postgres:16-alpine",
		testcontainers.WithExposedPorts("5432/tcp"),
		testcontainers.WithEnv(map[string]string{
			"POSTGRES_DB":       "testdb",
			"POSTGRES_USER":     "otelc",
			"POSTGRES_PASSWORD": "otelc",
		}),
		// On first start the image initialises the database with a temporary
		// server, then restarts it, so an open port alone can still answer
		// with "the database system is starting up". The ready line is logged
		// once by the temporary server and once by the real one.
		testcontainers.WithWaitStrategy(
			wait.ForAll(
				wait.ForLog("database system is ready to accept connections").WithOccurrence(2),
				wait.ForListeningPort("5432/tcp"),
			).WithDeadline(60*time.Second),
		),
	)
	testcontainers.CleanupContainer(t, ctr)
	require.NoError(t, err)

	host, err := ctr.Host(t.Context())
	require.NoError(t, err)
	mapped, err := ctr.MappedPort(t.Context(), "5432/tcp")
	require.NoError(t, err)
	return host, int(mapped.Num())
}

func pgxSpans(td ptrace.Traces) []ptrace.Span {
	return spansByScope(td, pgxScope)
}

func spansByScope(td ptrace.Traces, scopeName string) []ptrace.Span {
	var spans []ptrace.Span
	for i := range td.ResourceSpans().Len() {
		rs := td.ResourceSpans().At(i)
		for j := range rs.ScopeSpans().Len() {
			ss := rs.ScopeSpans().At(j)
			if ss.Scope().Name() != scopeName {
				continue
			}
			for k := range ss.Spans().Len() {
				spans = append(spans, ss.Spans().At(k))
			}
		}
	}
	return spans
}
