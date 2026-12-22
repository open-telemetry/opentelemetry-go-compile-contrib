// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestDBClient(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "dbclient", "go", "build", "-a", "-trimpath")

	t.Run("Ping", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=ping")

		span := f.RequireSingleSpan()
		require.Equal(t, "PING testdb", span.Name())
		testutil.RequireDBClientSemconv(t, span,
			"PING",
			"ping",
			"unknown", 0,
			"testdb",
		)
	})

	t.Run("OpenDB", func(t *testing.T) {
		// Exercises sql.OpenDB's driver.Connector path (hook_opendb):
		// beforeOpenDBInstrumentation must resolve the connector's driver
		// back to the registered "mysql" name so the DSN is parsed with the
		// MySQL parser instead of falling to "unknown"/other_sql.
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=opendb")

		span := f.RequireSingleSpan()
		require.Equal(t, "PING testdb", span.Name())
		testutil.RequireDBClientSemconv(t, span,
			"PING",
			"ping",
			"127.0.0.1", 3306,
			"testdb",
		)
		testutil.RequireAttribute(t, span, "db.system.name", "mysql")
	})

	t.Run("Exec", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=exec")

		span := f.RequireSingleSpan()
		require.Equal(t, "INSERT testdb", span.Name())
		testutil.RequireDBClientSemconv(t, span,
			"INSERT",
			"INSERT INTO users (name, email) VALUES (?, ?)",
			"unknown", 0,
			"testdb",
		)
	})

	t.Run("Query", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=query")

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, "SELECT testdb", span.Name())
		testutil.RequireDBClientSemconv(t, span,
			"SELECT",
			"SELECT id, name FROM users WHERE name = ?",
			"unknown", 0,
			"testdb",
		)
		requireRowsSpan(t, f.Traces(), span, "rows SELECT testdb", 1)
		require.Len(t, testutil.AllSpans(f.Traces()), 2, "the query span and its rows span")
	})

	t.Run("QueryRow", func(t *testing.T) {
		// QueryRowContext runs QueryContext, and Row.Scan reads the row.
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=query-row")

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, "SELECT testdb", span.Name())
		requireRowsSpan(t, f.Traces(), span, "rows SELECT testdb", 1)
	})

	for _, tc := range []struct {
		op   string
		rows int64
	}{
		{"late-eof", 1},
		{"late-close", 1},
		{"late-query-row", 1},
		{"empty", 0},
		{"cancel_at_eof", 0},
		{"two_sets", 1},
		{"close-error", 1},
	} {
		t.Run(tc.op, func(t *testing.T) {
			f := testutil.NewTestFixture(t)
			f.Run("dbclient", "-op="+tc.op)
			query := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
			rows := requireRowsSpan(t, f.Traces(), query, "rows SELECT testdb", tc.rows)
			require.Len(t, testutil.AllSpans(f.Traces()), 2)
			if tc.op == "close-error" {
				require.Equal(t, ptrace.StatusCodeError, rows.Status().Code())
				require.Equal(t, "EOF", rows.Status().Message())
			} else {
				require.Equal(t, ptrace.StatusCodeUnset, rows.Status().Code())
				testutil.RequireNoAttribute(t, rows, "error.type")
			}
		})
	}

	t.Run("QueryCanceledBeforeFirstNext", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		f.Run("dbclient", "-op=first-canceled")
		query := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		rows := requireRowsSpan(t, f.Traces(), query, "rows SELECT testdb", 0)
		require.Equal(t, ptrace.StatusCodeError, rows.Status().Code())
		require.Equal(t, "context canceled", rows.Status().Message())
		require.Len(t, testutil.AllSpans(f.Traces()), 2)
	})

	t.Run("QueryCanceledUnread", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		f.Run("dbclient", "-op=never-read")
		f.RequireSingleSpan()
	})

	// The app waits for the rows span before its deferred Close.
	for _, op := range []string{"query-canceled", "query-canceled-no-next"} {
		t.Run(op, func(t *testing.T) {
			f := testutil.NewTestFixture(t)
			f.Run("dbclient", "-op="+op)
			query := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
			rows := requireRowsSpan(t, f.Traces(), query, "rows SELECT testdb", 1)
			require.Equal(t, ptrace.StatusCodeError, rows.Status().Code())
			require.Equal(t, "context canceled", rows.Status().Message())
			require.NotEmpty(t, testutil.Attrs(rows)["error.type"])
		})
	}

	t.Run("QueryNotRead", func(t *testing.T) {
		// Rows closed without a call to Next get no rows span.
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=commented-query")

		span := f.RequireSingleSpan()
		require.Equal(t, "SELECT testdb", span.Name())
	})

	t.Run("QueryRowsDisabled", func(t *testing.T) {
		// Disabling the database/sql instrumentation also stops rows spans.
		f := testutil.NewTestFixture(t)
		f.SetEnv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "database")

		f.Run("dbclient", "-op=query")

		require.Empty(t, testutil.AllSpans(f.Traces()))
	})

	t.Run("QueryWithBatchSpanProcessor", func(t *testing.T) {
		// The default batch span processor still holds the span when main
		// returns, so it must be flushed on the way out.
		f := testutil.NewTestFixture(t)
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")

		f.Run("dbclient", "-op=query")

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, "SELECT testdb", span.Name())
		requireRowsSpan(t, f.Traces(), span, "rows SELECT testdb", 1)
	})

	t.Run("QueryWithBatchSpanProcessorAndOSExit", func(t *testing.T) {
		// os.Exit skips deferred calls, so the flush on the way out must not
		// depend on main returning.
		f := testutil.NewTestFixture(t)
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")

		f.Run("dbclient", "-op=query", "-exit")

		span := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, "SELECT testdb", span.Name())
		requireRowsSpan(t, f.Traces(), span, "rows SELECT testdb", 1)
	})

	t.Run("QueryWithLeadingComment", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=commented-query")

		span := f.RequireSingleSpan()
		require.Equal(t, "SELECT testdb", span.Name())
		testutil.RequireDBClientSemconv(t, span,
			"SELECT",
			"-- name: GetUserByName :many\nSELECT id, name FROM users WHERE name = ?",
			"unknown", 0,
			"testdb",
		)
	})

	t.Run("PrepareAndQuery", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=prepare")

		// PrepareContext doesn't create a span directly, but stmt.QueryContext does
		spans := testutil.AllSpans(f.Traces())
		require.GreaterOrEqual(t, len(spans), 1, "Expected at least 1 span from prepared statement query")

		// Find the query span from stmt.QueryContext
		stmtSpan := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, "SELECT testdb", stmtSpan.Name())
	})

	t.Run("TxStmtContext", func(t *testing.T) {
		// A statement reused inside a transaction via (*Tx).StmtContext must
		// keep its span name and db.query.text (issue #1469).
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=tx-stmt")

		stmtSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBOperationNameKey), "SELECT"),
		)
		require.Equal(t, "SELECT testdb", stmtSpan.Name())
		testutil.RequireDBClientSemconv(t, stmtSpan,
			"SELECT",
			"SELECT id FROM users WHERE name = ?",
			"unknown", 0,
			"testdb",
		)
	})

	t.Run("Conn", func(t *testing.T) {
		// A query and a prepared statement run on a *sql.Conn rather than on the
		// *sql.DB. Their spans only learn the connection's identity because the
		// hooks copy it from the pool onto the Conn, and from the Conn onto the
		// statement. A DSN with a real address and database name is used so that
		// each copy has to carry every field to pass.
		f := testutil.NewTestFixture(t)

		f.Run("dbclient",
			"-driver=mysql",
			"-dsn=user:pass@tcp(127.0.0.1:3306)/inventory",
			"-op=conn",
		)

		const connQuery = "SELECT id, name FROM users WHERE name = ?"
		querySpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBQueryTextKey), connQuery),
		)
		require.Equal(t, "SELECT inventory", querySpan.Name())
		testutil.RequireDBClientSemconv(t, querySpan,
			"SELECT", connQuery,
			"127.0.0.1", 3306,
			"inventory",
		)

		const stmtQuery = "SELECT id FROM users WHERE name = ?"
		stmtSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBQueryTextKey), stmtQuery),
		)
		require.Equal(t, "SELECT inventory", stmtSpan.Name())
		testutil.RequireDBClientSemconv(t, stmtSpan,
			"SELECT", stmtQuery,
			"127.0.0.1", 3306,
			"inventory",
		)
	})

	t.Run("Transaction", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=tx")

		spans := testutil.AllSpans(f.Traces())
		// BeginTx -> ExecContext -> Commit = 3 spans
		require.Equal(t, 3, len(spans), "Expected 3 spans for transaction: begin, exec, commit")

		beginSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "START"),
		)
		require.Equal(t, "START testdb", beginSpan.Name())

		execSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "INSERT"),
		)
		require.Equal(t, "INSERT testdb", execSpan.Name())

		commitSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "COMMIT"),
		)
		require.Equal(t, "COMMIT testdb", commitSpan.Name())

		// Regression for #1187: Commit must land in the same trace as BeginTx,
		// not get orphaned onto its own trace by starting from
		// context.Background(). (ExecContext's span isn't asserted here: it
		// takes its own ctx argument from the caller, independent of the
		// transaction's begin context, so it isn't guaranteed to match.)
		require.Equal(t, beginSpan.TraceID(), commitSpan.TraceID(),
			"commit span must share the transaction's trace, not start a new one")
	})

	t.Run("TransactionRollback", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=tx-rollback")

		beginSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "START"),
		)

		rollbackSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute("db.operation.name", "ROLLBACK"),
		)
		require.Equal(t, "ROLLBACK testdb", rollbackSpan.Name())

		// Regression for #1187: same fix as Commit, via the same txContext
		// helper, but exercised independently so a change that fixes one and
		// breaks the other doesn't slip through untested.
		require.Equal(t, beginSpan.TraceID(), rollbackSpan.TraceID(),
			"rollback span must share the transaction's trace, not start a new one")
	})

	t.Run("TransactionFailure", func(t *testing.T) {
		// Verifies fix for issue #835: when db.BeginTx returns an error,
		// afterTxInstrumentation must still call instrumentEnd so the span
		// is correctly ended with an error status (no span leak).
		f := testutil.NewTestFixture(t)

		f.Run("dbclient", "-op=tx-fail")

		// Exactly one span: the failed START TRANSACTION span.
		span := f.RequireSingleSpan()
		require.Equal(t, "START testdb", span.Name())

		// The span status must be Error to reflect the failed BeginTx.
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code(),
			"failed BeginTx span must have Error status")
		require.NotEmpty(t, testutil.Attrs(span)["error.type"],
			"failed BeginTx span must record error.type")
	})

	t.Run("All", func(t *testing.T) {
		f := testutil.NewTestFixture(t)

		f.Run("dbclient",
			"-driver=testdb",
			"-dsn=user:pass@tcp(127.0.0.1:3306)/testdb?charset=utf8",
			"-op=all",
		)

		// "all" operation produces 7 spans:
		//   PING (PingContext)
		//   INSERT (ExecContext)
		//   SELECT (QueryContext)
		//   SELECT (Stmt.QueryContext via PrepareContext)
		//   START (BeginTx)
		//   INSERT (Tx.ExecContext)
		//   COMMIT (Tx.Commit)
		spans := testutil.AllSpans(f.Traces())
		require.GreaterOrEqual(t, len(spans), 7, "Expected at least 7 spans")

		// For "testdb" driver, parseDSN returns an error (unknown driver),
		// so beforeOpenInstrumentation falls back to "unknown" as the endpoint.
		const serverAddr = "unknown"

		pingSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBOperationNameKey), "PING"),
		)
		testutil.RequireDBClientSemconv(t, pingSpan,
			"PING",
			"ping",
			serverAddr, 0,
			"testdb",
		)

		execSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBQueryTextKey), "INSERT INTO users (name, email) VALUES (?, ?)"),
		)
		testutil.RequireDBClientSemconv(t, execSpan,
			"INSERT",
			"INSERT INTO users (name, email) VALUES (?, ?)",
			serverAddr, 0,
			"testdb",
		)

		querySpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBQueryTextKey), "SELECT id, name FROM users WHERE name = ?"),
		)
		testutil.RequireDBClientSemconv(t, querySpan,
			"SELECT",
			"SELECT id, name FROM users WHERE name = ?",
			serverAddr, 0,
			"testdb",
		)

		beginSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBOperationNameKey), "START"),
		)
		testutil.RequireDBClientSemconv(t, beginSpan,
			"START",
			"START TRANSACTION",
			serverAddr, 0,
			"testdb",
		)

		commitSpan := testutil.RequireSpan(t, f.Traces(),
			testutil.IsClient,
			testutil.HasAttribute(string(semconv.DBOperationNameKey), "COMMIT"),
		)
		testutil.RequireDBClientSemconv(t, commitSpan,
			"COMMIT",
			"COMMIT",
			serverAddr, 0,
			"testdb",
		)
	})

	t.Run("DSN Parsing", func(t *testing.T) {
		tests := []struct {
			name       string
			driverName string
			dsn        string
			wantAddr   string
			wantPort   int64 // 0: server.port must be absent
			wantDb     string
			// transport is the expected network.transport. Empty means
			// the attribute must be absent.
			transport string
		}{
			{
				name:       "MySQL standard tcp",
				driverName: "mysql",
				dsn:        "user:pass@tcp(127.0.0.1:3306)/inventory",
				wantAddr:   "127.0.0.1",
				wantPort:   3306,
				wantDb:     "inventory",
				transport:  "tcp",
			},
			{
				name:       "Postgres URL format with port",
				driverName: "postgres",
				dsn:        "postgres://user:pass@localhost:5432/reporting?sslmode=disable",
				wantAddr:   "localhost",
				wantPort:   5432,
				wantDb:     "reporting",
				transport:  "tcp",
			},
			{
				name:       "Postgres URL format default port",
				driverName: "postgres",
				dsn:        "postgres://localhost/reporting",
				wantAddr:   "localhost",
				wantPort:   5432,
				wantDb:     "reporting",
				transport:  "tcp",
			},
			{
				name:       "SQL Server URL format",
				driverName: "sqlserver",
				dsn:        "sqlserver://sa:password@localhost:1433?database=master",
				wantAddr:   "localhost",
				wantPort:   1433,
				wantDb:     "master",
				transport:  "tcp",
			},
			{
				// Regression test for #1131: the address/database separator
				// for a non-parenthesized "unix:" DSN is the last '/', not
				// the first, because the socket path owns every '/' before
				// it. Asserted end-to-end here so the parsed DSNInfo is
				// verified to reach the span attributes, not just the
				// parser output in isolation.
				name:       "MySQL non-parenthesized unix socket",
				driverName: "mysql",
				dsn:        "user:pass@unix:/tmp/mysql.sock/inventory",
				wantAddr:   "/tmp/mysql.sock",
				wantPort:   0,
				wantDb:     "inventory",
				transport:  "unix",
			},
			{
				// A socket gets no server.port: libpq only uses the port to
				// name the socket file.
				name:       "Postgres unix socket directory",
				driverName: "postgres",
				dsn:        "host=/var/run/postgresql dbname=reporting",
				wantAddr:   "/var/run/postgresql",
				wantPort:   0,
				wantDb:     "reporting",
				transport:  "unix",
			},
			{
				name:       "MySQL named pipe",
				driverName: "mysql",
				dsn:        `user:pass@pipe(\\.\pipe\MySQL)/inventory`,
				wantAddr:   `\\.\pipe\MySQL`,
				wantPort:   0,
				wantDb:     "inventory",
				transport:  "pipe",
			},
			{
				name:       "MySQL udp",
				driverName: "mysql",
				dsn:        "user:pass@udp(127.0.0.1:3306)/inventory",
				wantAddr:   "127.0.0.1",
				wantPort:   3306,
				wantDb:     "inventory",
				transport:  "udp",
			},
			{
				// SQLite runs inside the application: there is no server,
				// so no server.address and no network.transport.
				name:       "SQLite3 local file",
				driverName: "sqlite3",
				dsn:        "file:test.db?cache=shared",
				wantAddr:   "",
				wantPort:   0,
				wantDb:     "test.db",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				f := testutil.NewTestFixture(t)
				f.Run("dbclient",
					"-driver="+tt.driverName,
					"-dsn="+tt.dsn,
					"-op=ping",
				)

				span := f.RequireSingleSpan()
				testutil.RequireDBClientSemconv(t, span,
					"PING",
					"ping",
					tt.wantAddr, tt.wantPort,
					tt.wantDb,
				)
				if tt.wantPort == 0 {
					testutil.RequireNoAttribute(t, span, string(semconv.ServerPortKey))
				}
				if tt.transport == "" {
					testutil.RequireNoAttribute(t, span, string(semconv.NetworkTransportKey))
				} else {
					testutil.RequireAttribute(t, span, string(semconv.NetworkTransportKey), tt.transport)
				}
			})
		}
	})
}

// requireRowsSpan finds the rows span of query and checks that it is an
// internal child of query that starts when query ends, named name, with
// db.response.returned_rows set to rows.
func requireRowsSpan(t *testing.T, td ptrace.Traces, query ptrace.Span, name string, rows int64) ptrace.Span {
	t.Helper()
	s := testutil.RequireSpan(t, td, testutil.HasName(name))
	require.Equal(t, ptrace.SpanKindInternal, s.Kind())
	require.Equal(t, query.TraceID(), s.TraceID())
	require.Equal(t, query.SpanID(), s.ParentSpanID(), "the rows span is a child of the query span")
	// The SDK derives the query end from a monotonic duration, while the rows
	// start is captured separately from the wall clock. Allow for clock rounding.
	require.GreaterOrEqual(t, uint64(s.StartTimestamp())+uint64(time.Microsecond), uint64(query.EndTimestamp()),
		"the read starts when the query returns")
	require.GreaterOrEqual(t, s.EndTimestamp(), s.StartTimestamp())
	testutil.RequireAttribute(t, s, string(semconv.DBResponseReturnedRowsKey), rows)
	return s
}
