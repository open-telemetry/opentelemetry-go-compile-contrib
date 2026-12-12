// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package pgx

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

type customCtxKey struct{}

type mockCustomTracer struct {
	queryStartCalled bool
	queryEndCalled   bool
	receivedStartCtx bool
}

func (m *mockCustomTracer) TraceQueryStart(
	ctx context.Context,
	_ *pgx.Conn,
	_ pgx.TraceQueryStartData,
) context.Context {
	m.queryStartCalled = true
	return context.WithValue(ctx, customCtxKey{}, "custom-value")
}

func (m *mockCustomTracer) TraceQueryEnd(
	ctx context.Context,
	_ *pgx.Conn,
	_ pgx.TraceQueryEndData,
) {
	m.queryEndCalled = true
	if val, ok := ctx.Value(customCtxKey{}).(string); ok && val == "custom-value" {
		m.receivedStartCtx = true
	}
}

func setupTestTracer(t *testing.T) (*tracetest.SpanRecorder, *tracer) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(sdktrace.NewTracerProvider())
	})

	tr := &tracer{
		tr: tp.Tracer(instrumentationName),
	}

	return sr, tr
}

func TestOperationName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"SELECT * FROM users", "SELECT"},
		{"SELECT'hunter2' FROM t", "SELECT"},
		{"  insert into table", "INSERT"},
		{"UPDATE foo SET a=1", "UPDATE"},
		{"DELETE FROM bar", "DELETE"},
		{"/* leading comment */ SELECT 1", "SELECT"},
		{"/* nested /* comment */ */ UPDATE t SET x=1", "UPDATE"},
		{"-- line comment\nSELECT 1", "SELECT"},
		{"", ""},
		{"   ", ""},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.want, operationName(tt.input))
		})
	}
}

func TestSanitizeSQL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "string literal",
			input: "SELECT * FROM users WHERE name = 'John Doe'",
			want:  "SELECT * FROM users WHERE name = ?",
		},
		{
			name:  "string literal with escaped quotes",
			input: "SELECT 'It''s a secret'",
			want:  "SELECT ?",
		},
		{
			name:  "standard conforming string with backslash before closing quote",
			input: "SELECT 'foo\\' FROM test WHERE id = 'secret'",
			want:  "SELECT ? FROM test WHERE id = ?",
		},
		{
			name:  "escape string literal with escaped quote",
			input: "SELECT E'foo\\'bar' FROM test WHERE id = 'secret'",
			want:  "SELECT E? FROM test WHERE id = ?",
		},
		{
			name:  "integer literal",
			input: "SELECT * FROM users WHERE id = 123",
			want:  "SELECT * FROM users WHERE id = ?",
		},
		{
			name:  "decimal literal",
			input: "SELECT * FROM products WHERE price > 49.99",
			want:  "SELECT * FROM products WHERE price > ?",
		},
		{
			name:  "preserves parameter placeholders",
			input: "SELECT * FROM users WHERE id = $1 AND tenant = $2",
			want:  "SELECT * FROM users WHERE id = $1 AND tenant = $2",
		},
		{
			name:  "preserves column names with numbers",
			input: "SELECT col1, field_2 FROM table1",
			want:  "SELECT col1, field_2 FROM table1",
		},
		{
			name:  "preserves multi-digit identifiers",
			input: "SELECT col123, t100 FROM table100 WHERE id23 = 42",
			want:  "SELECT col123, t100 FROM table100 WHERE id23 = ?",
		},
		{
			name:  "multiple mixed literals",
			input: "INSERT INTO users (name, age, secret) VALUES ('Alice', 30, 's3cr3t')",
			want:  "INSERT INTO users (name, age, secret) VALUES (?, ?, ?)",
		},
		{
			name:  "dollar-quoted string",
			input: "INSERT INTO secrets VALUES ($$supersecret$$)",
			want:  "INSERT INTO secrets VALUES (?)",
		},
		{
			name:  "dollar-quoted string with multi-byte unicode runes",
			input: "INSERT INTO secrets VALUES ($$hello 世界$$), ('confidential')",
			want:  "INSERT INTO secrets VALUES (?), (?)",
		},
		{
			name:  "tagged dollar-quoted string with multi-byte unicode runes",
			input: "SELECT $tag$こんにちは世界$tag$ FROM test WHERE secret = 'hidden'",
			want:  "SELECT ? FROM test WHERE secret = ?",
		},
		{
			name:  "dollar in expression is not a dollar-quote tag",
			input: "SELECT col$a=col$b WHERE secret = 'hunter2'",
			want:  "SELECT col$a=col$b WHERE secret = ?",
		},
		{
			name:  "dollar-quoted string after operator",
			input: "SELECT * FROM t WHERE secret=$$hunter2$$",
			want:  "SELECT * FROM t WHERE secret=?",
		},
		{
			name:  "double-quoted identifier containing apostrophe",
			input: `SELECT "o'brien" FROM t WHERE secret = 'hunter2'`,
			want:  `SELECT "o'brien" FROM t WHERE secret = ?`,
		},
		{
			name:  "double-quoted identifier with escaped quotes and spaces",
			input: `SELECT "col""name", "user name" FROM "my""table" WHERE id = 'secret'`,
			want:  `SELECT "col""name", "user name" FROM "my""table" WHERE id = ?`,
		},
		{
			name:  "preserves line comments",
			input: "-- get user\nSELECT * FROM users WHERE id = 1",
			want:  "-- get user\nSELECT * FROM users WHERE id = ?",
		},
		{
			name:  "line comment ended by carriage return",
			input: "SELECT 1 -- note\r'sample'",
			want:  "SELECT ? -- note\r?",
		},
		{
			name:  "preserves block comments",
			input: "/* query */ SELECT * FROM users WHERE id = 1",
			want:  "/* query */ SELECT * FROM users WHERE id = ?",
		},
		{
			name:  "nested block comment containing quotes",
			input: "SELECT /* a /* b */ ' */ 'hunter2'",
			want:  "SELECT /* a /* b */ ' */ ?",
		},
		{
			name:  "hexadecimal numeric literal",
			input: "SELECT 0x1F2E",
			want:  "SELECT ?",
		},
		{
			name:  "numeric literal with digit separators",
			input: "SELECT 1_000_000",
			want:  "SELECT ?",
		},
		{
			name:  "hexadecimal numeric literal with digit separators",
			input: "SELECT 0x1F_2E",
			want:  "SELECT ?",
		},
		{
			name:  "binary and octal numeric literals",
			input: "SELECT 0b1010, 0o755",
			want:  "SELECT ?, ?",
		},
		{
			name:  "float with digit separators and exponent",
			input: "SELECT 1_000.500_001e+2",
			want:  "SELECT ?",
		},
		{
			name:  "identifier containing dollar tag is not treated as dollar quote",
			input: "SELECT col$tag$ FROM t WHERE id = 1",
			want:  "SELECT col$tag$ FROM t WHERE id = ?",
		},
		{
			name:  "identifier containing double dollar is not treated as dollar quote",
			input: "SELECT col$$ FROM t WHERE id = 1",
			want:  "SELECT col$$ FROM t WHERE id = ?",
		},
		{
			name:  "multiple identifiers with dollar tags do not pair across literals",
			input: "SELECT a$x$, 'secret', b$x$ FROM t",
			want:  "SELECT a$x$, ?, b$x$ FROM t",
		},
		{
			name:  "empty query",
			input: "",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, sanitizeSQL(tt.input))
		})
	}
}

func TestSanitizeSQL_OptInRawQuery(t *testing.T) {
	t.Setenv(rawQueryEnv, "true")
	query := "SELECT * FROM users WHERE secret = 'confidential' AND pin = 1234"
	assert.Equal(t, query, sanitizeSQL(query))
}

func TestConfigAttributes(t *testing.T) {
	cfg, err := pgx.ParseConfig("postgres://myuser:mypass@example.com:5433/sampledb")
	require.NoError(t, err)

	attrs := configAttributes(cfg)
	attrMap := make(map[string]any, len(attrs))
	for _, a := range attrs {
		attrMap[string(a.Key)] = a.Value.AsInterface()
	}

	assert.Equal(t, "postgresql", attrMap[string(semconv.DBSystemNameKey)])
	assert.Equal(t, "sampledb", attrMap[string(semconv.DBNamespaceKey)])
	assert.Equal(t, "example.com", attrMap[string(semconv.ServerAddressKey)])
	assert.Equal(t, "tcp", attrMap[string(semconv.NetworkTransportKey)])
	assert.Equal(t, int64(5433), attrMap[string(semconv.ServerPortKey)])
	assert.NotContains(t, attrMap, "db.user")
}

func TestConfigAttributes_UnixSocket(t *testing.T) {
	cfg, err := pgx.ParseConfig("postgres://myuser:mypass@/sampledb?host=/var/run/postgresql")
	require.NoError(t, err)

	attrs := configAttributes(cfg)
	attrMap := make(map[string]any, len(attrs))
	for _, a := range attrs {
		attrMap[string(a.Key)] = a.Value.AsInterface()
	}

	assert.Equal(t, "postgresql", attrMap[string(semconv.DBSystemNameKey)])
	assert.Equal(t, "sampledb", attrMap[string(semconv.DBNamespaceKey)])
	assert.Equal(t, "/var/run/postgresql", attrMap[string(semconv.ServerAddressKey)])
	assert.Equal(t, "unix", attrMap[string(semconv.NetworkTransportKey)])
	assert.NotContains(t, attrMap, string(semconv.ServerPortKey))
}

func TestTracer_TraceQuery_LiteralSanitization(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	ctx := context.Background()
	ctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{
		SQL: "SELECT * FROM users WHERE email = 'sensitive@example.com' AND role_id = 42",
	})

	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
		Err: nil,
	})

	spans := sr.Ended()
	require.Len(t, spans, 1)

	span := spans[0]
	assert.Equal(t, "SELECT", span.Name())
	assert.Equal(t, codes.Unset, span.Status().Code)

	attrMap := make(map[string]any)
	for _, a := range span.Attributes() {
		attrMap[string(a.Key)] = a.Value.AsInterface()
	}

	assert.Equal(t, "postgresql", attrMap[string(semconv.DBSystemNameKey)])
	assert.Equal(t, "SELECT", attrMap[string(semconv.DBOperationNameKey)])
	// Ensure literal strings and numbers are sanitized out of query text
	assert.Equal(t, "SELECT * FROM users WHERE email = ? AND role_id = ?", attrMap[string(semconv.DBQueryTextKey)])
}

func TestTracer_TraceQuery_Error(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	t.Run("non-PgError sets _OTHER", func(t *testing.T) {
		ctx := context.Background()
		ctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{
			SQL: "INVALID SQL STATEMENT",
		})

		testErr := errors.New("syntax error")
		tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
			Err: testErr,
		})

		spans := sr.Ended()
		require.Len(t, spans, 1)

		span := spans[0]
		assert.Equal(t, codes.Error, span.Status().Code)
		assert.Equal(t, "syntax error", span.Status().Description)
		require.Len(t, span.Events(), 1)
		assert.Equal(t, "exception", span.Events()[0].Name)

		attrMap := make(map[string]any)
		for _, a := range span.Attributes() {
			attrMap[string(a.Key)] = a.Value.AsInterface()
		}
		assert.Equal(t, "_OTHER", attrMap[string(semconv.ErrorTypeKey)])
		assert.NotContains(t, attrMap, string(semconv.DBResponseStatusCodeKey))
	})

	t.Run("PgError sets SQLSTATE for error.type and db.response.status_code", func(t *testing.T) {
		ctx := context.Background()
		ctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{
			SQL: "SELECT * FROM missing_table",
		})

		pgErr := &pgconn.PgError{
			Severity: "ERROR",
			Code:     "42P01",
			Message:  `relation "missing_table" does not exist`,
		}
		tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{
			Err: pgErr,
		})

		spans := sr.Ended()
		require.Len(t, spans, 2)

		span := spans[1]
		assert.Equal(t, codes.Error, span.Status().Code)
		attrMap := make(map[string]any)
		for _, a := range span.Attributes() {
			attrMap[string(a.Key)] = a.Value.AsInterface()
		}
		assert.Equal(t, "42P01", attrMap[string(semconv.ErrorTypeKey)])
		assert.Equal(t, "42P01", attrMap[string(semconv.DBResponseStatusCodeKey)])
	})
}

func TestTracer_TraceQuery_EmptyOperationFallback(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	ctx := context.Background()
	ctx = tr.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{
		SQL: "/* comment only */",
	})
	tr.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "postgresql", spans[0].Name())
}

func TestTracer_TraceBatch(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	ctx := context.Background()
	ctx = tr.TraceBatchStart(ctx, nil, pgx.TraceBatchStartData{})
	tr.TraceBatchQuery(ctx, nil, pgx.TraceBatchQueryData{
		SQL: "INSERT INTO tbl VALUES (1)",
	})
	tr.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "BATCH", spans[0].Name())
}

func TestTracer_TraceCopyFrom(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	ctx := context.Background()
	ctx = tr.TraceCopyFromStart(ctx, nil, pgx.TraceCopyFromStartData{
		TableName: pgx.Identifier{"public", "users"},
	})
	tr.TraceCopyFromEnd(ctx, nil, pgx.TraceCopyFromEndData{})

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, `COPY "public"."users"`, spans[0].Name())

	attrMap := make(map[string]any)
	for _, a := range spans[0].Attributes() {
		attrMap[string(a.Key)] = a.Value.AsInterface()
	}
	assert.Equal(t, "\"public\".\"users\"", attrMap[string(semconv.DBCollectionNameKey)])
}

func TestTracer_TracePrepare(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	sr, tr := setupTestTracer(t)

	ctx := context.Background()
	ctx = tr.TracePrepareStart(ctx, nil, pgx.TracePrepareStartData{
		Name: "stmt1",
		SQL:  "SELECT * FROM items WHERE id = $1",
	})
	tr.TracePrepareEnd(ctx, nil, pgx.TracePrepareEndData{})

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, "PREPARE", spans[0].Name())

	attrMap := make(map[string]any)
	for _, a := range spans[0].Attributes() {
		attrMap[string(a.Key)] = a.Value.AsInterface()
	}
	assert.NotContains(t, attrMap, "db.prepared_statement.name")
}

func TestChainTracer(t *testing.T) {
	custom := &mockCustomTracer{}
	otelTr := newTracer()

	chained := chainTracer(custom, otelTr)
	require.NotNil(t, chained)

	// Verify idempotency (chaining again with otelTr does not duplicate)
	chainedAgain := chainTracer(chained, otelTr)
	assert.Same(t, chained, chainedAgain)

	ctx := context.Background()
	ctx = chained.TraceQueryStart(ctx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	chained.TraceQueryEnd(ctx, nil, pgx.TraceQueryEndData{})

	assert.True(t, custom.queryStartCalled)
	assert.True(t, custom.queryEndCalled)
	assert.True(t, custom.receivedStartCtx)
}

func handleMockPostgresConn(c net.Conn) {
	defer c.Close()
	buf := make([]byte, 1024)
	n, err := c.Read(buf)
	if err != nil || n < 8 {
		return
	}

	// SSLRequest code: 80877103 (0x04d2162f)
	if n == 8 && binary.BigEndian.Uint32(buf[4:8]) == 80877103 {
		// Deny SSL with 'N'
		if _, writeErr := c.Write([]byte{'N'}); writeErr != nil {
			return
		}
		// Read subsequent StartupMessage
		n, err = c.Read(buf)
		if err != nil || n == 0 {
			return
		}
	}

	// Reply AuthenticationOk + ReadyForQuery
	authOk := []byte{'R', 0, 0, 0, 8, 0, 0, 0, 0}
	ready := []byte{'Z', 0, 0, 0, 5, 'I'}
	if _, writeErr := c.Write(append(authOk, ready...)); writeErr != nil {
		return
	}

	for {
		n, err = c.Read(buf)
		if err != nil || n == 0 {
			return
		}
		if buf[0] == 'X' { // Terminate
			return
		}
		if buf[0] == 'Q' { // Query
			cmdComplete := []byte{'C', 0, 0, 0, 13, 'S', 'E', 'L', 'E', 'C', 'T', ' ', '1', 0}
			if _, writeErr := c.Write(append(cmdComplete, ready...)); writeErr != nil {
				return
			}
		}
	}
}

func TestConnect_MockServer(t *testing.T) {
	cfg, err := pgx.ParseConfig("postgres://testuser:testpass@localhost:5432/testdb?sslmode=disable")
	require.NoError(t, err)

	cfg.DialFunc = func(_ context.Context, _, _ string) (net.Conn, error) {
		client, server := net.Pipe()
		go handleMockPostgresConn(server)
		return client, nil
	}

	// Simulate BeforeConnect hook setting the tracer
	hctx := hooktest.NewMockHookContext(context.Background(), cfg)
	BeforeConnect(hctx, context.Background(), cfg)
	require.NotNil(t, cfg.Tracer)

	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	require.NoError(t, err)
	defer conn.Close(context.Background())

	assert.NotNil(t, conn)
}

func TestHooks_InjectTracer(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")

	t.Run("BeforeConnect", func(t *testing.T) {
		cfg := &pgx.ConnConfig{}
		hctx := hooktest.NewMockHookContext(context.Background(), cfg)
		BeforeConnect(hctx, context.Background(), cfg)
		assert.NotNil(t, cfg.Tracer)
	})
}

func TestDisabledInstrumentation(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "pgx")

	sr, tr := setupTestTracer(t)

	cfg := &pgx.ConnConfig{}
	hctx := hooktest.NewMockHookContext(context.Background(), cfg)
	BeforeConnect(hctx, context.Background(), cfg)
	assert.Nil(t, cfg.Tracer)

	// Start an enclosing parent span to ensure disabled tracer methods never mutate or end it.
	outerCtx, outerSpan := tr.tr.Start(context.Background(), "HTTP GET /items")
	testErr := errors.New("db error")

	qCtx := tr.TraceQueryStart(outerCtx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	assert.Equal(t, outerCtx, qCtx)
	tr.TraceQueryEnd(qCtx, nil, pgx.TraceQueryEndData{Err: testErr})

	bCtx := tr.TraceBatchStart(outerCtx, nil, pgx.TraceBatchStartData{})
	assert.Equal(t, outerCtx, bCtx)
	tr.TraceBatchQuery(bCtx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1", Err: testErr})
	tr.TraceBatchEnd(bCtx, nil, pgx.TraceBatchEndData{Err: testErr})

	cCtx := tr.TraceCopyFromStart(outerCtx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}})
	assert.Equal(t, outerCtx, cCtx)
	tr.TraceCopyFromEnd(cCtx, nil, pgx.TraceCopyFromEndData{Err: testErr})

	pCtx := tr.TracePrepareStart(outerCtx, nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
	assert.Equal(t, outerCtx, pCtx)
	tr.TracePrepareEnd(pCtx, nil, pgx.TracePrepareEndData{Err: testErr})

	assert.Empty(t, sr.Ended())
	assert.True(t, outerSpan.IsRecording())
	outerSpan.End()

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "HTTP GET /items", ended[0].Name())
	assert.Equal(t, codes.Unset, ended[0].Status().Code)
	assert.Empty(t, ended[0].Events())
}

func TestSuppressedByDatabaseSQL(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "pgx")
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")

	sr, tr := setupTestTracer(t)

	outerCtx, outerSpan := tr.tr.Start(context.Background(), "SELECT testdb")
	suppressedCtx := runtime.SuppressSQLDriverInstrumentation(outerCtx)

	qCtx := tr.TraceQueryStart(suppressedCtx, nil, pgx.TraceQueryStartData{SQL: "SELECT 1"})
	tr.TraceQueryEnd(qCtx, nil, pgx.TraceQueryEndData{Err: errors.New("query err")})

	bCtx := tr.TraceBatchStart(suppressedCtx, nil, pgx.TraceBatchStartData{})
	tr.TraceBatchQuery(bCtx, nil, pgx.TraceBatchQueryData{SQL: "SELECT 1", Err: errors.New("batch err")})
	tr.TraceBatchEnd(bCtx, nil, pgx.TraceBatchEndData{})

	cCtx := tr.TraceCopyFromStart(suppressedCtx, nil, pgx.TraceCopyFromStartData{TableName: pgx.Identifier{"items"}})
	tr.TraceCopyFromEnd(cCtx, nil, pgx.TraceCopyFromEndData{})

	pCtx := tr.TracePrepareStart(suppressedCtx, nil, pgx.TracePrepareStartData{SQL: "SELECT 1"})
	tr.TracePrepareEnd(pCtx, nil, pgx.TracePrepareEndData{})

	assert.Empty(t, sr.Ended())
	assert.True(t, outerSpan.IsRecording())
	outerSpan.End()

	ended := sr.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, "SELECT testdb", ended[0].Name())
	assert.Equal(t, codes.Unset, ended[0].Status().Code)
}
