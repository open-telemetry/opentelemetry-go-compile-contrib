// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dsnparse

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseDSN_Postgres(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		wantHost string
		wantPort string
		wantDB   string
	}{
		// ---- URL format ----
		{
			name:     "url with credentials and port",
			dsn:      "postgres://user:pass@localhost:5432/mydb",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url no credentials",
			dsn:      "postgres://localhost:5432/mydb",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url no port uses default 5432",
			dsn:      "postgres://localhost/mydb",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "postgresql scheme",
			dsn:      "postgresql://user:pass@db.example.com:5433/prod",
			wantHost: "db.example.com",
			wantPort: "5433",
			wantDB:   "prod",
		},
		{
			name:     "url with query params",
			dsn:      "postgres://user:pass@host:5432/mydb?sslmode=require&connect_timeout=5",
			wantHost: "host",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url with ip address",
			dsn:      "postgres://10.0.0.1:5432/mydb",
			wantHost: "10.0.0.1",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url with encoded password",
			dsn:      "postgres://user:p%40ss@host:5432/mydb",
			wantHost: "host",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url empty dbname",
			dsn:      "postgres://host:5432/",
			wantHost: "host",
			wantPort: "5432",
			wantDB:   "",
		},
		// ---- Libpq key=value format (the previously failing case) ----
		{
			name:     "libpq all fields",
			dsn:      "host=localhost port=5432 dbname=mydb",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "libpq no port uses default",
			dsn:      "host=db.example.com dbname=prod",
			wantHost: "db.example.com",
			wantPort: "5432",
			wantDB:   "prod",
		},
		{
			name:     "libpq with extra fields",
			dsn:      "host=localhost port=5432 dbname=mydb user=alice password=secret sslmode=disable",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "libpq single-quoted host",
			dsn:      "host='db.example.com' port=5432 dbname=prod",
			wantHost: "db.example.com",
			wantPort: "5432",
			wantDB:   "prod",
		},
		{
			name:     "libpq only dbname uses default host and port",
			dsn:      "dbname=mydb",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "libpq custom port",
			dsn:      "host=replica.internal port=5433 dbname=analytics",
			wantHost: "replica.internal",
			wantPort: "5433",
			wantDB:   "analytics",
		},
		{
			name:     "libpq single-quoted dbname with space",
			dsn:      "host=localhost port=5432 dbname='my db'",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "my db",
		},
		// ---- comma separated host lists: the first host is reported ----
		{
			name:     "url with two hosts",
			dsn:      "postgres://user:pass@h1:5432,h2:5433/mydb",
			wantHost: "h1",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url with two hosts, first has no port",
			dsn:      "postgres://h1,h2:5433/mydb",
			wantHost: "h1",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "libpq key value with two hosts and ports",
			dsn:      "host=h1,h2 port=5433,5434 dbname=mydb",
			wantHost: "h1",
			wantPort: "5433",
			wantDB:   "mydb",
		},
		{
			name:     "libpq empty first port keeps the default",
			dsn:      "host=h1,h2 port=,5433 dbname=mydb",
			wantHost: "h1",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "libpq empty first host reports no address",
			dsn:      "host=,h2 port=5433 dbname=mydb",
			wantHost: "",
			wantPort: "5433",
			wantDB:   "mydb",
		},
		{
			name:     "libpq empty first port in a repeated port keyword resets the default",
			dsn:      "host=h1,h2 port=6543 port=,5433 dbname=db",
			wantHost: "h1",
			wantPort: "5432",
			wantDB:   "db",
		},
		{
			name:     "libpq empty first host in a repeated host keyword drops the earlier one",
			dsn:      "host=old host=,standby dbname=db",
			wantHost: "",
			wantPort: "5432",
			wantDB:   "db",
		},
		{
			name:     "url with a port on the first host and a bare second host",
			dsn:      "postgres://h1:6543,h2/mydb",
			wantHost: "h1",
			wantPort: "6543",
			wantDB:   "mydb",
		},
		{
			name:     "url with an ipv6 first host and a host list",
			dsn:      "postgres://[::1]:5432,h2:5433/mydb",
			wantHost: "::1",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "url host list keeps the userinfo",
			dsn:      "postgres://us%40er:p%2Cass@h1:6543,h2/mydb?sslmode=disable",
			wantHost: "h1",
			wantPort: "6543",
			wantDB:   "mydb",
		},
		// ---- host and port given as query parameters ----
		{
			name:     "url with host and port in the query",
			dsn:      "postgres://user@/mydb?host=dbhost&port=6543",
			wantHost: "dbhost",
			wantPort: "6543",
			wantDB:   "mydb",
		},
		{
			name:     "url with unix socket directory in the query",
			dsn:      "postgres:///mydb?host=/var/run/postgresql",
			wantHost: "/var/run/postgresql",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "query host and port override the authority",
			dsn:      "postgres://real:5432/mydb?host=other&port=6543",
			wantHost: "other",
			wantPort: "6543",
			wantDB:   "mydb",
		},
		{
			name:     "url with percent-encoded socket dir in the query",
			dsn:      "postgres:///mydb?host=%2Fvar%2Flib%2Fpostgresql",
			wantHost: "/var/lib/postgresql",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		{
			name:     "query port with an empty first entry gives the default port",
			dsn:      "postgres://primary:6543,standby:6544/db?port=,5433",
			wantHost: "primary",
			wantPort: "5432",
			wantDB:   "db",
		},
		{
			name:     "query host with an empty first entry means no address",
			dsn:      "postgres://primary:6543/db?host=,standby",
			wantHost: "",
			wantPort: "6543",
			wantDB:   "db",
		},
		{
			name:     "url with query port and authority host",
			dsn:      "postgres://h1/mydb?port=6543",
			wantHost: "h1",
			wantPort: "6543",
			wantDB:   "mydb",
		},
		{
			name:     "libpq spaces around the equals sign",
			dsn:      "host = replica.internal port = 5433 dbname = analytics",
			wantHost: "replica.internal",
			wantPort: "5433",
			wantDB:   "analytics",
		},
		{
			name:     "libpq quoted value after spaces around the equals sign",
			dsn:      "host = localhost dbname = 'my db'",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "my db",
		},
		{
			name:     "libpq escaped space in an unquoted value",
			dsn:      "host=localhost dbname=my\\ db port=5433",
			wantHost: "localhost",
			wantPort: "5433",
			wantDB:   "my db",
		},
		{
			name:     "libpq trailing escaped space is kept",
			dsn:      "host=localhost dbname=my\\ ",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "my ",
		},
		{
			name:     "libpq trailing unescaped whitespace is ignored",
			dsn:      "host=localhost dbname=mydb \t\n ",
			wantHost: "localhost",
			wantPort: "5432",
			wantDB:   "mydb",
		},
		// pgx uses the same DSN format
		{
			name:     "pgx driver url format",
			dsn:      "postgres://user:pass@host:5432/mydb",
			wantHost: "host",
			wantPort: "5432",
			wantDB:   "mydb",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, driver := range []string{"postgres", "pgx", "postgresql"} {
				got := ParseDSN(driver, tt.dsn)
				assert.Equal(t, tt.wantHost, got.Host, "driver=%s Host", driver)
				assert.Equal(t, tt.wantPort, got.Port, "driver=%s Port", driver)
				assert.Equal(t, tt.wantDB, got.DBName, "driver=%s DBName", driver)
			}
		})
	}
}

func TestParseDSN_MySQL(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		wantHost string
		wantPort string
		wantDB   string
	}{
		// ---- Standard go-sql-driver/mysql format (parenthesised address) ----
		{
			name:     "full credentials tcp",
			dsn:      "user:pass@tcp(localhost:3306)/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "no password",
			dsn:      "user@tcp(localhost:3306)/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "no credentials",
			dsn:      "tcp(localhost:3306)/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "ip address",
			dsn:      "user:pass@tcp(127.0.0.1:3306)/mydb",
			wantHost: "127.0.0.1",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "with query params",
			dsn:      "user:pass@tcp(localhost:3306)/mydb?charset=utf8&timeout=5s",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "remote host",
			dsn:      "user:pass@tcp(db.example.com:3306)/prod",
			wantHost: "db.example.com",
			wantPort: "3306",
			wantDB:   "prod",
		},
		{
			name:     "tcp no port",
			dsn:      "user:pass@tcp(localhost)/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "password with @ symbol uses last @",
			dsn:      "user:p@ss@tcp(host:3306)/mydb",
			wantHost: "host",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "password with opening parenthesis",
			dsn:      "user:pa(ss@tcp(db.example.com:3306)/app",
			wantHost: "db.example.com",
			wantPort: "3306",
			wantDB:   "app",
		},
		{
			name:     "password with multiple delimiters",
			dsn:      "user:p@secret/hidden?tail@tcp(db.example.com:3306)/app",
			wantHost: "db.example.com",
			wantPort: "3306",
			wantDB:   "app",
		},
		{
			name:     "missing database separator is not parsed",
			dsn:      "user:pa(ss@tcp(db.example.com:3306)",
			wantHost: "",
			wantPort: "",
			wantDB:   "",
		},
		{
			name:     "password with slash and no database separator",
			dsn:      "user:pa/ss@host:3306",
			wantHost: "",
			wantPort: "",
			wantDB:   "",
		},
		{
			name:     "query param with at sign",
			dsn:      "user:pass@tcp(host:3306)/db?x=a@b/c",
			wantHost: "b",
			wantPort: "3306",
			wantDB:   "c",
		},
		{
			name:     "unix socket",
			dsn:      "user:pass@unix(/tmp/mysql.sock)/mydb",
			wantHost: "/tmp/mysql.sock",
			wantPort: "",
			wantDB:   "mydb",
		},
		{
			name:     "just dbname via slash",
			dsn:      "/mydb",
			wantHost: "",
			wantPort: "",
			wantDB:   "mydb",
		},
		{
			name:     "credentials and dbname only",
			dsn:      "user:pass@/mydb",
			wantHost: "",
			wantPort: "",
			wantDB:   "mydb",
		},
		// ---- Non-standard format without parentheses (previously failing case) ----
		{
			name:     "tcp protocol with bare port",
			dsn:      "user:pass@tcp:3306/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "no protocol host:port",
			dsn:      "user:pass@localhost:3306/mydb",
			wantHost: "localhost",
			wantPort: "3306",
			wantDB:   "mydb",
		},
		{
			name:     "ip host:port no protocol",
			dsn:      "user:pass@10.0.0.5:3306/proddb",
			wantHost: "10.0.0.5",
			wantPort: "3306",
			wantDB:   "proddb",
		},
		{
			name:     "empty db after slash",
			dsn:      "user:pass@tcp(host:3306)/",
			wantHost: "host",
			wantPort: "3306",
			wantDB:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseDSN("mysql", tt.dsn)
			assert.Equal(t, tt.wantHost, got.Host, "Host")
			assert.Equal(t, tt.wantPort, got.Port, "Port")
			assert.Equal(t, tt.wantDB, got.DBName, "DBName")
		})
	}
}

func TestParseDSN_SQLite(t *testing.T) {
	tests := []struct {
		name   string
		dsn    string
		wantDB string
	}{
		// ---- file: URI format (the previously failing case) ----
		{
			name:   "file URI with query params",
			dsn:    "file:test.db?cache=shared",
			wantDB: "test.db",
		},
		{
			name:   "file URI no params",
			dsn:    "file:test.db",
			wantDB: "test.db",
		},
		{
			name:   "file URI absolute path",
			dsn:    "file:/var/lib/myapp/data.db",
			wantDB: "data.db",
		},
		{
			name:   "file URI relative path with dirs",
			dsn:    "file:../data/test.db?mode=ro",
			wantDB: "test.db",
		},
		{
			name:   "file URI in-memory",
			dsn:    "file::memory:?cache=shared",
			wantDB: ":memory:",
		},
		{
			name:   "file URI double-slash in-memory",
			dsn:    "file://:memory:",
			wantDB: ":memory:",
		},
		// ---- :memory: shorthand ----
		{
			name:   "in-memory shorthand",
			dsn:    ":memory:",
			wantDB: ":memory:",
		},
		// ---- bare filename ----
		{
			name:   "bare filename",
			dsn:    "test.db",
			wantDB: "test.db",
		},
		{
			name:   "bare filename with query",
			dsn:    "test.db?cache=shared",
			wantDB: "test.db",
		},
		{
			name:   "bare path",
			dsn:    "/var/lib/data.db",
			wantDB: "data.db",
		},
		{
			name:   "production db name",
			dsn:    "file:production.sqlite3?mode=ro&cache=shared",
			wantDB: "production.sqlite3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, driver := range []string{"sqlite3", "sqlite"} {
				got := ParseDSN(driver, tt.dsn)
				assert.Empty(t, got.Host, "driver=%s SQLite has no server", driver)
				assert.Empty(t, got.Port, "driver=%s SQLite has no server", driver)
				assert.Equal(t, tt.wantDB, got.DBName, "driver=%s DBName", driver)
			}
		})
	}
}

func TestParseDSN_SQLServer(t *testing.T) {
	tests := []struct {
		name     string
		dsn      string
		wantHost string
		wantPort string
		wantDB   string
	}{
		// ---- URL format ----
		{
			name:     "sqlserver url",
			dsn:      "sqlserver://user:pass@host:1433?database=mydb",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "sqlserver url with a capitalized database parameter",
			dsn:      "sqlserver://user:pass@host:1444?Database=mydb&app+name=x",
			wantHost: "host",
			wantPort: "1444",
			wantDB:   "mydb",
		},
		{
			name:     "odbc prefix",
			dsn:      "odbc:server=db.example.com,1444;database=mydb;user id=sa;password=secret",
			wantHost: "db.example.com",
			wantPort: "1444",
			wantDB:   "mydb",
		},
		{
			name:     "odbc prefix default port",
			dsn:      "odbc:Server=db.example.com;Database=mydb",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "odbc prefix with a url in the password",
			dsn:      "odbc:server=db.example.com;password=a://b;database=mydb",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "mssql url",
			dsn:      "mssql://user:pass@host:1433?database=mydb",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "sqlserver url default port",
			dsn:      "sqlserver://user:pass@db.example.com?database=prod",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "prod",
		},
		{
			name:     "sqlserver url ip",
			dsn:      "sqlserver://sa:secret@10.0.0.1:1433?database=sales",
			wantHost: "10.0.0.1",
			wantPort: "1433",
			wantDB:   "sales",
		},
		// ---- ADO.NET semicolon key=value format ----
		{
			name:     "ado.net lowercase keys",
			dsn:      "server=host;port=1433;database=mydb;user id=sa;password=secret",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net mixed case keys",
			dsn:      "Server=db.example.com;Database=prod;User Id=sa;Password=secret",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "prod",
		},
		{
			name:     "ado.net server with comma port",
			dsn:      "Server=host,1434;Database=mydb;User Id=sa;Password=secret",
			wantHost: "host",
			wantPort: "1434",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net server with tcp protocol prefix",
			dsn:      "Server=tcp:db.example.com,1434;Database=mydb;User Id=sa;Password=p",
			wantHost: "db.example.com",
			wantPort: "1434",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net tcp protocol prefix is case insensitive",
			dsn:      "server=TCP:db.example.com;initial catalog=sales;user id=sa",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "sales",
		},
		{
			name:     "ado.net tcp protocol prefix with bracketed ipv6",
			dsn:      "Server=tcp:[2001:db8::1],1433;database=mydb",
			wantHost: "2001:db8::1",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net initial catalog key",
			dsn:      "server=host;initial catalog=mydb;user id=sa",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net data source key",
			dsn:      "data source=db.example.com;initial catalog=sales;user id=sa;password=p",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "sales",
		},
		{
			name:     "ado.net server with backslash instance",
			dsn:      "Server=host\\SQLEXPRESS;Database=mydb;User Id=sa;Password=p",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net server with backslash instance and port",
			dsn:      "Server=host\\SQLEXPRESS,1433;Database=mydb;User Id=sa;Password=p",
			wantHost: "host",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net data source with backslash instance and non-default port",
			dsn:      "Data Source=db.example.com\\PROD,14330;Initial Catalog=sales",
			wantHost: "db.example.com",
			wantPort: "14330",
			wantDB:   "sales",
		},
		{
			name:     "ado.net address key",
			dsn:      "Address=db.example.com,14330;Database=mydb",
			wantHost: "db.example.com",
			wantPort: "14330",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net network address key",
			dsn:      "Network Address=db.example.com;Database=mydb",
			wantHost: "db.example.com",
			wantPort: "1433",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net addr key with odbc prefix",
			dsn:      "odbc:Addr=tcp:db.example.com\\PROD,14330;Database=mydb",
			wantHost: "db.example.com",
			wantPort: "14330",
			wantDB:   "mydb",
		},
		{
			name:     "ado.net server with bracketed ipv6 and port",
			dsn:      "Server=[::1],1433;Database=mydb",
			wantHost: "::1",
			wantPort: "1433",
			wantDB:   "mydb",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, driver := range []string{"sqlserver", "mssql"} {
				got := ParseDSN(driver, tt.dsn)
				assert.Equal(t, tt.wantHost, got.Host, "driver=%s Host", driver)
				assert.Equal(t, tt.wantPort, got.Port, "driver=%s Port", driver)
				assert.Equal(t, tt.wantDB, got.DBName, "driver=%s DBName", driver)
			}
		})
	}
}

func TestParseDSN_UnknownDriver(t *testing.T) {
	got := ParseDSN("someunknowndriver", "host=localhost")
	assert.Equal(t, DSNInfo{}, got)
	assert.Equal(t, "", got.Addr())
}

func TestParseDSN_BestEffortUnknownDriver(t *testing.T) {
	// An unregistered driver with a URL-shaped DSN falls back to a best-effort
	// parse instead of silently returning an empty address.
	got := ParseDSN("exoticdb", "exoticdb://dbhost:9999/mydb")
	assert.Equal(t, "dbhost", got.Host)
	assert.Equal(t, "9999", got.Port)
	assert.Equal(t, "mydb", got.DBName)
	assert.Equal(t, "dbhost:9999", got.Addr())
}

func TestRegisterDSNParser(t *testing.T) {
	// A custom parser registered for a new driver name is used by ParseDSN.
	RegisterDSNParser("customdriver", DSNParserFunc(func(string) DSNInfo {
		return DSNInfo{Host: "custom-host", Port: "1234", DBName: "customdb"}
	}))
	got := ParseDSN("customdriver", "anything")
	assert.Equal(t, "custom-host:1234", got.Addr())
	assert.Equal(t, "customdb", got.DBName)
}

func TestRegisterDSNParser_OverridesBuiltin(t *testing.T) {
	// Registering an already-known driver name overwrites the built-in parser.
	// Restore the built-in afterwards so other tests are unaffected.
	t.Cleanup(func() {
		RegisterDSNParser("mysql", DSNParserFunc(parseMySQLDSN))
	})
	RegisterDSNParser("mysql", DSNParserFunc(func(string) DSNInfo {
		return DSNInfo{Host: "overridden", Port: "1"}
	}))
	got := ParseDSN("mysql", "user:pass@tcp(127.0.0.1:3306)/db")
	assert.Equal(t, "overridden:1", got.Addr())
}

func TestRegisterDSNParsers(t *testing.T) {
	// Batch registration makes every provided parser available.
	RegisterDSNParsers(map[string]DSNParser{
		"batchdriver1": DSNParserFunc(func(string) DSNInfo { return DSNInfo{Host: "h1", Port: "11"} }),
		"batchdriver2": DSNParserFunc(func(string) DSNInfo { return DSNInfo{Host: "h2", Port: "22"} }),
	})
	assert.Equal(t, "h1:11", ParseDSN("batchdriver1", "x").Addr())
	assert.Equal(t, "h2:22", ParseDSN("batchdriver2", "x").Addr())
}

func TestRegistry_ZeroValue(t *testing.T) {
	// sql.Open can run during another package's initialization, before this
	// package's variables are set, so an unset registry must still resolve the
	// built-in parsers and accept registrations.
	var r registry
	p, ok := r.lookup("mysql")
	assert.True(t, ok)
	assert.Equal(t, "127.0.0.1:3306", p.Parse("user:pass@tcp(127.0.0.1:3306)/db").Addr())
	_, ok = r.lookup("unknown-driver")
	assert.False(t, ok)

	r.register("mysql", DSNParserFunc(func(string) DSNInfo { return DSNInfo{Host: "custom", Port: "1"} }))
	p, ok = r.lookup("mysql")
	assert.True(t, ok)
	assert.Equal(t, "custom:1", p.Parse("anything").Addr())
}

func TestHasParser(t *testing.T) {
	for _, driver := range []string{"mysql", "postgres", "godror", "sqlserver"} {
		assert.True(t, HasParser(driver), "driver=%s", driver)
	}
	assert.False(t, HasParser("hasparser-unregistered"))

	RegisterDSNParser("hasparser-custom", DSNParserFunc(func(string) DSNInfo { return DSNInfo{} }))
	assert.True(t, HasParser("hasparser-custom"))
}

func TestParseDSN_PostgresAliases(t *testing.T) {
	// pgx and lib/pq share the PostgreSQL DSN format and resolve identically.
	for _, driver := range []string{"postgres", "postgresql", "pgx", "lib/pq"} {
		t.Run(driver, func(t *testing.T) {
			got := ParseDSN(driver, "postgres://user:pass@pghost:5432/mydb")
			assert.Equal(t, "pghost", got.Host)
			assert.Equal(t, "5432", got.Port)
			assert.Equal(t, "mydb", got.DBName)
		})
	}
}

func TestDSNInfo_Addr(t *testing.T) {
	tests := []struct {
		info DSNInfo
		want string
	}{
		{DSNInfo{Host: "localhost", Port: "5432"}, "localhost:5432"},
		{DSNInfo{Host: "localhost", Port: ""}, "localhost"},
		{DSNInfo{Host: "", Port: "5432"}, ""},
		{DSNInfo{}, ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.info.Addr())
	}
}

func TestDSNInfo_Endpoint(t *testing.T) {
	tests := []struct {
		info DSNInfo
		want string
	}{
		{DSNInfo{Host: "db", Port: "5432", Transport: TransportTCP}, "db:5432"},
		// A parser that sets no transport is read as TCP.
		{DSNInfo{Host: "db", Port: "5432"}, "db:5432"},
		{DSNInfo{Host: "::1", Port: "3306"}, "[::1]:3306"},
		{DSNInfo{Host: "127.0.0.1", Port: "3306", Transport: TransportUDP}, "udp://127.0.0.1:3306"},
		// A socket or pipe has no port, even when the parser filled one in.
		{DSNInfo{Host: "/var/run/postgresql", Port: "5432", Transport: TransportUnix}, "unix:///var/run/postgresql"},
		{DSNInfo{Host: `\\.\pipe\MySQL`, Transport: TransportPipe}, `pipe://\\.\pipe\MySQL`},
		{DSNInfo{Port: "5432", Transport: TransportUnix}, ""},
		{DSNInfo{}, ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.info.Endpoint(), "%+v", tt.info)
	}
}

func TestParseDSN_Transport(t *testing.T) {
	tests := []struct {
		driver, dsn  string
		wantEndpoint string
		wantPort     string
		wantDB       string
	}{
		{"postgres", "host=db.example.com port=6432 dbname=app", "db.example.com:6432", "6432", "app"},
		{"postgres", "postgres://db.example.com/app", "db.example.com:5432", "5432", "app"},
		{"postgres", "host=/var/run/postgresql dbname=app", "unix:///var/run/postgresql", "5432", "app"},
		{"postgres", "postgres:///app?host=/var/run/postgresql", "unix:///var/run/postgresql", "5432", "app"},
		{"postgres", "host=@/var/run/postgresql dbname=app", "unix://@/var/run/postgresql", "5432", "app"},
		// libpq connects over TCP to hostaddr, and uses host only to name the
		// server.
		{"postgres", "hostaddr=127.0.0.1 host=/tmp dbname=app", "127.0.0.1:5432", "5432", "app"},
		{"postgres", "hostaddr=127.0.0.1 port=5433 dbname=app", "127.0.0.1:5433", "5433", "app"},
		{"postgres", "host=db.example.com hostaddr=10.0.0.5 dbname=app", "db.example.com:5432", "5432", "app"},
		{"postgres", "postgres:///app?host=/tmp&hostaddr=127.0.0.1", "127.0.0.1:5432", "5432", "app"},
		{"postgres", "postgres://db.example.com/app?hostaddr=10.0.0.5", "db.example.com:5432", "5432", "app"},
		{"postgres", "host='' dbname=app", "", "5432", "app"},
		{"postgres", "dbname=app", "localhost:5432", "5432", "app"},
		{"postgres", "host=C:/temp dbname=app", "unix://C:/temp", "5432", "app"},
		// libpq reads a backslash in a value as an escape.
		{"postgres", `host=C:\\temp dbname=app`, `unix://C:\temp`, "5432", "app"},
		{"mysql", "user:pw@tcp(db.example.com:3306)/app", "db.example.com:3306", "3306", "app"},
		{"mysql", "user:pw@udp(127.0.0.1:3306)/app", "udp://127.0.0.1:3306", "3306", "app"},
		{"mysql", "user:pw@unix(/tmp/mysql.sock)/app", "unix:///tmp/mysql.sock", "", "app"},
		{"mysql", "user:pw@unix(./mysql.sock)/app", "unix://./mysql.sock", "", "app"},
		{"mysql", "user:pw@unix(mysql.sock)/app", "unix://mysql.sock", "", "app"},
		{"mysql", "user:pw@unix(/tmp/db:1/mysql.sock)/app", "unix:///tmp/db:1/mysql.sock", "", "app"},
		{"mysql", `user:pw@pipe(\\.\pipe\MySQL)/app`, `pipe://\\.\pipe\MySQL`, "", "app"},
		{"mysql", "unix:/tmp/mysql.sock/app?tls=a/b", "unix:///tmp/mysql.sock", "", "app"},
		{"mysql", "user:pass@tcp:3306/app", "localhost:3306", "3306", "app"},
		{"sqlite3", "file:test.db?cache=shared", "", "", "test.db"},
	}
	for _, tt := range tests {
		t.Run(tt.driver+" "+tt.dsn, func(t *testing.T) {
			got := ParseDSN(tt.driver, tt.dsn)
			assert.Equal(t, tt.wantEndpoint, got.Endpoint())
			assert.Equal(t, tt.wantPort, got.Port)
			assert.Equal(t, tt.wantDB, got.DBName)
		})
	}
}

func TestParseDbName(t *testing.T) {
	tests := []struct {
		name string
		dsn  string
		want string
	}{
		{
			name: "standard url dbname",
			dsn:  "postgres://user:pass@host:5432/mydb",
			want: "mydb",
		},
		{
			name: "mysql standard",
			dsn:  "user:pass@tcp(host:3306)/mydb",
			want: "mydb",
		},
		{
			name: "with query string",
			dsn:  "user:pass@tcp(host:3306)/mydb?charset=utf8",
			want: "mydb",
		},
		{
			name: "url encoded dbname",
			dsn:  "postgres://host/my%20db",
			want: "my db",
		},
		{
			name: "no slash returns empty",
			dsn:  "host=localhost dbname=mydb",
			want: "",
		},
		{
			name: "sqlite bare filename",
			dsn:  "file:test.db?cache=shared",
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ParseDbName(tt.dsn))
		})
	}
}

func TestParseDSN_SQLitePreviouslyFailing(t *testing.T) {
	// Regression test: prior to this fix, file:test.db?cache=shared returned
	// DBName="" because ParseDbName found no '/' in the string.
	got := ParseDSN("sqlite3", "file:test.db?cache=shared")
	assert.Equal(t, "test.db", got.DBName, "DBName must be the filename, not empty")
	assert.Empty(t, got.Host)
}

func TestParseDSN_PostgresLibpqPreviouslyFailing(t *testing.T) {
	// Regression test: prior to this fix, the libpq KV format fell through the
	// URL check (wrong scheme) and returned addr="unknown" / dbname="".
	got := ParseDSN("postgres", "host=localhost port=5432 dbname=mydb")
	assert.Equal(t, "localhost", got.Host)
	assert.Equal(t, "5432", got.Port)
	assert.Equal(t, "mydb", got.DBName)
}

func TestParseDSN_MySQLNoParensPreviouslyFailing(t *testing.T) {
	// Regression test: prior to this fix, user:pass@tcp:3306/dbname returned
	// an error because the parser required parentheses around the address.
	got := ParseDSN("mysql", "user:pass@tcp:3306/mydb")
	assert.Equal(t, "localhost", got.Host)
	assert.Equal(t, "3306", got.Port)
	assert.Equal(t, "mydb", got.DBName)
}

func TestParseDSN_MySQLNoParensUnixSocketWithQueryParam(t *testing.T) {
	// Regression test: a '/' inside a query param value used to confuse the
	// separator search, since it ran over the whole DSN instead of stopping
	// at the '?'.
	got := ParseDSN("mysql", "unix:/tmp/mysql.sock/db?tls=a/b")
	assert.Equal(t, "/tmp/mysql.sock", got.Host)
	assert.Equal(t, "db", got.DBName)
}

func TestParseDSN_SQLServerDatabaseParameterCase(t *testing.T) {
	tests := []struct {
		name   string
		dsn    string
		wantDB string
	}{
		{
			name:   "lowercase before capitalized",
			dsn:    "sqlserver://user:pass@host:1433?database=first&Database=second",
			wantDB: "first",
		},
		{
			name:   "capitalized before lowercase",
			dsn:    "sqlserver://user:pass@host:1433?Database=second&database=first",
			wantDB: "first",
		},
		{
			name:   "only a mixed case key",
			dsn:    "sqlserver://user:pass@host:1433?DataBase=mydb",
			wantDB: "mydb",
		},
		{
			name:   "several mixed case keys use the first",
			dsn:    "sqlserver://user:pass@host:1433?DATABASE=one&Database=two&DataBase=three",
			wantDB: "one",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A map iteration order changes between runs, so repeat the parse.
			for range 50 {
				info := ParseDSN("sqlserver", tt.dsn)
				assert.Equal(t, tt.wantDB, info.DBName)
			}
		})
	}
}
