// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDbClientRequestTraceAttrs(t *testing.T) {
	tests := []struct {
		name     string
		req      DatabaseSqlRequest
		expected map[string]interface{}
	}{
		{
			name: "basic select query",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT * FROM users WHERE id=?",
				Endpoint:   "127.0.0.1:3306",
				DriverName: "mysql",
				Dsn:        "user:pass@tcp(127.0.0.1:3306)/testdb",
				DbName:     "testdb",
				Params:     []any{1},
			},
			expected: map[string]interface{}{
				"db.system.name":    "mysql",
				"db.operation.name": "SELECT",
				"db.namespace":      "testdb",
				"server.address":    "127.0.0.1",
				"server.port":       int64(3306),
				"network.transport": "tcp",
				"db.query.text":     "SELECT * FROM users WHERE id=?",
			},
		},
		{
			name: "insert query with postgres",
			req: DatabaseSqlRequest{
				OpType:     "INSERT",
				Sql:        "INSERT INTO users (name, email) VALUES (?, ?)",
				Endpoint:   "10.0.0.1:5432",
				DriverName: "postgres",
				Dsn:        "postgres://user:pass@10.0.0.1:5432/mydb",
				DbName:     "mydb",
				Params:     []any{"john", "john@example.com"},
			},
			expected: map[string]interface{}{
				"db.system.name":    "postgresql",
				"db.operation.name": "INSERT",
				"db.namespace":      "mydb",
				"server.address":    "10.0.0.1",
				"server.port":       int64(5432),
				"network.transport": "tcp",
				"db.query.text":     "INSERT INTO users (name, email) VALUES (?, ?)",
			},
		},
		{
			name: "sqlite3 driver",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT * FROM items",
				Endpoint:   "",
				DriverName: "sqlite3",
				Dsn:        "file:test.db",
				DbName:     "test",
			},
			expected: map[string]interface{}{
				"db.system.name":    "sqlite",
				"db.operation.name": "SELECT",
				"db.namespace":      "test",
				"db.query.text":     "SELECT * FROM items",
			},
		},
		{
			name: "sqlite driver (modernc.org/sqlite registers under \"sqlite\", not \"sqlite3\")",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT * FROM items",
				Endpoint:   "",
				DriverName: "sqlite",
				Dsn:        "file:test.db",
				DbName:     "test",
			},
			expected: map[string]any{
				"db.system.name":    "sqlite",
				"db.operation.name": "SELECT",
				"db.namespace":      "test",
				"db.query.text":     "SELECT * FROM items",
			},
		},
		{
			name: "clickhouse driver maps to clickhouse system name",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "localhost:9000",
				DriverName: "clickhouse",
				Dsn:        "tcp://localhost:9000/default",
				DbName:     "default",
			},
			expected: map[string]interface{}{
				"db.system.name":    "clickhouse",
				"db.operation.name": "SELECT",
				"db.namespace":      "default",
				"server.address":    "localhost",
				"server.port":       int64(9000),
				"network.transport": "tcp",
				"db.query.text":     "SELECT 1",
			},
		},
		{
			name: "unknown driver falls back to other_sql",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "localhost:9999",
				DriverName: "exoticdb",
				Dsn:        "exoticdb://localhost:9999/mydb",
				DbName:     "mydb",
			},
			expected: map[string]interface{}{
				"db.system.name":    "other_sql",
				"db.operation.name": "SELECT",
				"db.namespace":      "mydb",
				"server.address":    "localhost",
				"server.port":       int64(9999),
				"network.transport": "tcp",
				"db.query.text":     "SELECT 1",
			},
		},
		{
			name: "empty fields",
			req: DatabaseSqlRequest{
				OpType:     "",
				Sql:        "",
				Endpoint:   "",
				DriverName: "",
				Dsn:        "",
				DbName:     "",
			},
			expected: map[string]interface{}{
				"db.system.name":    "other_sql",
				"db.operation.name": "",
				"db.namespace":      "",
				"db.query.text":     "",
			},
		},
		{
			name: "ping operation",
			req: DatabaseSqlRequest{
				OpType:     "ping",
				Sql:        "ping",
				Endpoint:   "localhost:3306",
				DriverName: "mysql",
				Dsn:        "user:pass@tcp(localhost:3306)/testdb",
				DbName:     "testdb",
			},
			expected: map[string]interface{}{
				"db.system.name":    "mysql",
				"db.operation.name": "ping",
				"db.namespace":      "testdb",
				"server.address":    "localhost",
				"server.port":       int64(3306),
				"network.transport": "tcp",
				"db.query.text":     "ping",
			},
		},
		{
			name: "transaction begin",
			req: DatabaseSqlRequest{
				OpType:     "begin",
				Sql:        "START TRANSACTION",
				Endpoint:   "dbhost:3306",
				DriverName: "mysql",
				Dsn:        "user:pass@tcp(dbhost:3306)/prod",
				DbName:     "prod",
			},
			expected: map[string]interface{}{
				"db.system.name":    "mysql",
				"db.operation.name": "begin",
				"db.namespace":      "prod",
				"server.address":    "dbhost",
				"server.port":       int64(3306),
				"network.transport": "tcp",
				"db.query.text":     "START TRANSACTION",
			},
		},
		{
			name: "endpoint without port",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "dbhost",
				DriverName: "mysql",
				Dsn:        "user:pass@tcp(dbhost)/testdb",
				DbName:     "testdb",
			},
			expected: map[string]interface{}{
				"db.system.name":    "mysql",
				"db.operation.name": "SELECT",
				"db.namespace":      "testdb",
				"server.address":    "dbhost",
				"network.transport": "tcp",
				"db.query.text":     "SELECT 1",
			},
		},
		{
			name: "mysql unix socket",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "unix:///tmp/mysql.sock",
				DriverName: "mysql",
				Dsn:        "user:pass@unix(/tmp/mysql.sock)/testdb",
				DbName:     "testdb",
			},
			expected: map[string]any{
				"db.system.name":    "mysql",
				"db.operation.name": "SELECT",
				"db.namespace":      "testdb",
				"server.address":    "/tmp/mysql.sock",
				"network.transport": "unix",
				"db.query.text":     "SELECT 1",
			},
		},
		{
			name: "postgres unix socket directory",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT 1",
				Endpoint:   "unix:///var/run/postgresql",
				DriverName: "postgres",
				Dsn:        "host=/var/run/postgresql dbname=testdb",
				DbName:     "testdb",
			},
			expected: map[string]any{
				"db.system.name":    "postgresql",
				"db.operation.name": "SELECT",
				"db.namespace":      "testdb",
				"server.address":    "/var/run/postgresql",
				"network.transport": "unix",
				"db.query.text":     "SELECT 1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := DbClientRequestTraceAttrs(tt.req)
			require.NotNil(t, attrs)
			assert.True(t, len(attrs) > 0, "should return attributes")

			// Convert to map for easier assertion
			attrMap := make(map[string]interface{})
			for _, attr := range attrs {
				attrMap[string(attr.Key)] = attr.Value.AsInterface()
			}

			// Compare the whole set, so an attribute that must be absent
			// (server.address for SQLite) fails the test when present.
			assert.Equal(t, tt.expected, attrMap)
		})
	}
}

// TestDbClientRequestTraceAttrs_Endpoint covers each endpoint form that
// dsnparse.DSNInfo.Endpoint returns.
func TestDbClientRequestTraceAttrs_Endpoint(t *testing.T) {
	tests := []struct {
		endpoint string
		want     map[string]any
	}{
		{endpoint: "", want: map[string]any{}},
		{endpoint: UnknownServerAddress, want: map[string]any{"server.address": "unknown"}},
		{endpoint: "db.example.com", want: map[string]any{
			"server.address": "db.example.com", "network.transport": "tcp",
		}},
		{endpoint: "db.example.com:5432", want: map[string]any{
			"server.address": "db.example.com", "server.port": int64(5432), "network.transport": "tcp",
		}},
		{endpoint: "[::1]:3306", want: map[string]any{
			"server.address": "::1", "server.port": int64(3306), "network.transport": "tcp",
		}},
		{endpoint: "udp://127.0.0.1:3306", want: map[string]any{
			"server.address": "127.0.0.1", "server.port": int64(3306), "network.transport": "udp",
		}},
		{endpoint: "unix:///tmp/db:1/mysql.sock", want: map[string]any{
			"server.address": "/tmp/db:1/mysql.sock", "network.transport": "unix",
		}},
		{endpoint: "unix://@/var/run/postgresql", want: map[string]any{
			"server.address": "@/var/run/postgresql", "network.transport": "unix",
		}},
		{endpoint: `pipe://\\.\pipe\MySQL`, want: map[string]any{
			"server.address": `\\.\pipe\MySQL`, "network.transport": "pipe",
		}},
		{endpoint: "db.example.com:65535", want: map[string]any{
			"server.address": "db.example.com", "server.port": int64(65535), "network.transport": "tcp",
		}},
		{endpoint: "db.example.com:65536", want: map[string]any{
			"server.address": "db.example.com", "network.transport": "tcp",
		}},
		{endpoint: "db.example.com:99999", want: map[string]any{
			"server.address": "db.example.com", "network.transport": "tcp",
		}},
		{endpoint: "db.example.com:0", want: map[string]any{
			"server.address": "db.example.com", "network.transport": "tcp",
		}},
		{endpoint: "db.example.com:postgres", want: map[string]any{
			"server.address": "db.example.com", "network.transport": "tcp",
		}},
	}
	server := []string{"server.address", "server.port", "network.transport"}
	for _, tt := range tests {
		t.Run(tt.endpoint, func(t *testing.T) {
			got := map[string]any{}
			for _, attr := range DbClientRequestTraceAttrs(DatabaseSqlRequest{Endpoint: tt.endpoint}) {
				if slices.Contains(server, string(attr.Key)) {
					got[string(attr.Key)] = attr.Value.AsInterface()
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestDatabaseSqlRequest_Struct(t *testing.T) {
	req := DatabaseSqlRequest{
		OpType:     "SELECT",
		Sql:        "SELECT 1",
		Endpoint:   "localhost:3306",
		DriverName: "mysql",
		Dsn:        "user:pass@tcp(localhost:3306)/db",
		Params:     []any{1, "test"},
		DbName:     "testdb",
	}

	assert.Equal(t, "SELECT", req.OpType)
	assert.Equal(t, "SELECT 1", req.Sql)
	assert.Equal(t, "localhost:3306", req.Endpoint)
	assert.Equal(t, "mysql", req.DriverName)
	assert.Equal(t, "user:pass@tcp(localhost:3306)/db", req.Dsn)
	assert.Equal(t, []any{1, "test"}, req.Params)
	assert.Equal(t, "testdb", req.DbName)
}

func TestOperationName(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  string
	}{
		{name: "select", query: "SELECT * FROM users", want: "SELECT"},
		{name: "lowercase", query: "insert into t values (1)", want: "INSERT"},
		{name: "leading whitespace", query: "  \n\tupdate users set x=1", want: "UPDATE"},
		{name: "empty", query: "", want: ""},
		{name: "whitespace only", query: " \t\n ", want: ""},
		{name: "single token", query: "ping", want: "PING"},
		{name: "start transaction", query: "START TRANSACTION", want: "START"},
		{name: "newline after first token", query: "SELECT\n* FROM users", want: "SELECT"},
		{name: "tab after first token", query: "SELECT\t* FROM users", want: "SELECT"},
		{name: "repeated spaces after first token", query: "SELECT   * FROM users", want: "SELECT"},
		{name: "trailing whitespace", query: "COMMIT  \n", want: "COMMIT"},
		{name: "sqlc name comment", query: "-- name: GetAuthor :one\nSELECT id, name FROM authors WHERE id = $1", want: "SELECT"},
		{name: "line comment with CRLF", query: "-- note\r\ninsert into t values (1)", want: "INSERT"},
		{name: "several line comments", query: "\n\t-- one\n\t-- two\n\tCREATE INDEX i ON t(c)", want: "CREATE"},
		{name: "block comment", query: "/* app=shop */ UPDATE users SET x=1", want: "UPDATE"},
		{name: "multiline block comment", query: "/*\n * report\n */\nSELECT 1", want: "SELECT"},
		{name: "block then line comment", query: "/* a */ -- b\nDELETE FROM t", want: "DELETE"},
		{name: "comment after first token", query: "SELECT -- all\n* FROM users", want: "SELECT"},
		{name: "line comment ended by CR", query: "-- note\rSELECT 1", want: "SELECT"},
		{name: "slash star slash does not close the comment", query: "/*/ x */ SELECT 1", want: "SELECT"},
		{name: "line comment only", query: "-- nothing to run", want: ""},
		{name: "block comment only", query: "/* nothing to run */", want: ""},
		{name: "unterminated block comment", query: "/* SELECT 1", want: ""},
		{name: "trailing semicolon", query: "COMMIT;", want: "COMMIT"},
		{name: "begin with semicolon", query: "BEGIN; SELECT 1", want: "BEGIN"},
		{name: "block comment glued to the first token", query: "SELECT/* hint */1", want: "SELECT"},
		{name: "parenthesized select", query: "(SELECT id FROM a) UNION (SELECT id FROM b)", want: "SELECT"},
		{name: "star glued to the first token", query: "select*from t", want: "SELECT"},
		{name: "no letters keeps the first token", query: "{call proc()}", want: "{CALL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, OperationName(tt.query))
		})
	}
}

func TestSpanName(t *testing.T) {
	tests := []struct {
		name string
		req  DatabaseSqlRequest
		want string
	}{
		{
			name: "operation and namespace",
			req:  DatabaseSqlRequest{OpType: "SELECT", DbName: "shop", DriverName: "mysql"},
			want: "SELECT shop",
		},
		{
			name: "operation only",
			req:  DatabaseSqlRequest{OpType: "INSERT", DriverName: "postgres"},
			want: "INSERT",
		},
		{
			name: "namespace only",
			req:  DatabaseSqlRequest{DbName: "shop", DriverName: "mysql"},
			want: "shop",
		},
		{
			name: "neither falls back to the database system",
			req:  DatabaseSqlRequest{DriverName: "postgres"},
			want: "postgresql",
		},
		{
			name: "unknown driver",
			req:  DatabaseSqlRequest{DriverName: "custom"},
			want: "other_sql",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SpanName(tt.req))
		})
	}
}

func TestDbClientRequestTraceAttrs_ContainsExpectedKeys(t *testing.T) {
	req := DatabaseSqlRequest{
		OpType:     "query",
		Sql:        "SELECT * FROM orders",
		Endpoint:   "db.example.com:5432",
		DriverName: "postgres",
		Dsn:        "postgres://user:pass@db.example.com:5432/orders",
		DbName:     "orders",
	}

	attrs := DbClientRequestTraceAttrs(req)

	// Verify all expected keys are present
	keySet := make(map[string]bool)
	for _, attr := range attrs {
		keySet[string(attr.Key)] = true
	}

	expectedKeys := []string{
		"db.system.name",
		"db.operation.name",
		"db.namespace",
		"server.address",
		"server.port",
		"network.transport",
		"db.query.text",
	}

	for _, key := range expectedKeys {
		assert.True(t, keySet[key], "expected key %s not found in attributes", key)
	}
}

func TestDbClientRequestTraceAttrs_DoesNotGrowWhenPortPresent(t *testing.T) {
	attrs := DbClientRequestTraceAttrs(DatabaseSqlRequest{
		OpType:     "SELECT",
		Sql:        "SELECT * FROM users WHERE id=?",
		Endpoint:   "127.0.0.1:3306",
		DriverName: "mysql",
		DbName:     "testdb",
	})

	require.Len(t, attrs, 7)
	assert.Equal(t, 7, cap(attrs),
		"a 5-element literal that then appends server.port and db.system.name grows the slice")
}

func TestDbClientRequestTraceAttrs_DoesNotGrowWithoutPort(t *testing.T) {
	attrs := DbClientRequestTraceAttrs(DatabaseSqlRequest{
		OpType:     "SELECT",
		Sql:        "SELECT * FROM users WHERE id=?",
		Endpoint:   "127.0.0.1",
		DriverName: "postgres",
		DbName:     "testdb",
	})

	require.Len(t, attrs, 6)
	assert.Equal(t, 7, cap(attrs),
		"a 5-element literal that then appends db.system.name grows the slice")
}

func BenchmarkOperationName(b *testing.B) {
	// A statement long enough that splitting it into every token shows up.
	query := "SELECT u.id, u.name, u.email, o.total FROM users u " +
		"JOIN orders o ON o.user_id = u.id WHERE u.name = ? AND o.total > ? " +
		"ORDER BY o.total DESC LIMIT 10"

	b.ReportAllocs()
	for b.Loop() {
		_ = OperationName(query)
	}
}

func BenchmarkDbClientRequestTraceAttrs(b *testing.B) {
	tests := []struct {
		name string
		req  DatabaseSqlRequest
	}{
		{
			name: "with_port",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT id, name FROM users WHERE name = ?",
				Endpoint:   "127.0.0.1:3306",
				DriverName: "mysql",
				DbName:     "testdb",
			},
		},
		{
			name: "without_port",
			req: DatabaseSqlRequest{
				OpType:     "SELECT",
				Sql:        "SELECT id, name FROM users WHERE name = ?",
				Endpoint:   "127.0.0.1",
				DriverName: "postgres",
				DbName:     "testdb",
			},
		},
	}

	for _, tt := range tests {
		b.Run(tt.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = DbClientRequestTraceAttrs(tt.req)
			}
		})
	}
}
