// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"net"
	"strconv"
	"strings"
	"unicode"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

type DatabaseSqlRequest struct {
	OpType     string
	Sql        string
	Endpoint   string
	DriverName string
	Dsn        string
	Params     []any
	DbName     string
}

// OperationName returns the uppercased first keyword of a SQL statement for use
// as db.operation.name. Leading comments and opening parentheses are skipped,
// so "(SELECT 1) UNION (SELECT 2)" is a SELECT. The keyword ends at the first
// character that is not a letter, digit or underscore, which keeps the
// terminating semicolon of "COMMIT;" and an adjacent comment or operator out of
// the name. A statement that does not start with a keyword, such as an ODBC
// "{call proc()}", yields its first whitespace separated token. Empty,
// whitespace-only or comment-only input returns "".
func OperationName(query string) string {
	trimmed := skipLeadingComments(query)
	for {
		unwrapped := skipLeadingComments(strings.TrimLeft(trimmed, "("))
		if unwrapped == trimmed {
			break
		}
		trimmed = unwrapped
	}
	if trimmed == "" {
		return ""
	}
	end := strings.IndexFunc(trimmed, func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	switch end {
	case -1:
		// The whole statement is one keyword.
		end = len(trimmed)
	case 0:
		// Not a keyword. Only the first token is wanted, so cut at the first
		// space rather than splitting the whole statement into a slice.
		end = strings.IndexFunc(trimmed, unicode.IsSpace)
		if end == -1 {
			end = len(trimmed)
		}
	}
	return strings.ToUpper(trimmed[:end])
}

// skipLeadingComments trims leading whitespace and any "--" line comments and
// "/* */" block comments before the first token, such as the "-- name: ..."
// line that sqlc puts at the start of every generated query. An unterminated
// comment leaves nothing. Block comments do not nest, and MySQL executable
// comments ("/*! ... */") are skipped like any other block comment.
func skipLeadingComments(query string) string {
	s := strings.TrimSpace(query)
	for {
		switch {
		case strings.HasPrefix(s, "--"):
			end := strings.IndexAny(s, "\r\n")
			if end < 0 {
				return ""
			}
			s = strings.TrimSpace(s[end+1:])
		case strings.HasPrefix(s, "/*"):
			end := strings.Index(s[2:], "*/")
			if end < 0 {
				return ""
			}
			s = strings.TrimSpace(s[2+end+2:])
		default:
			return s
		}
	}
}

func DbClientRequestTraceAttrs(req DatabaseSqlRequest) []attribute.KeyValue {
	// Three attributes are always set, and at most four more are appended
	// below (address, transport, port and the database system), so size the
	// slice for all seven up front and skip the regrowth.
	attrs := make([]attribute.KeyValue, 0, 7)
	attrs = append(attrs,
		semconv.DBOperationName(req.OpType),
		semconv.DBNamespace(req.DbName),
		semconv.DBQueryText(req.Sql),
	)
	attrs = appendServerAttrs(attrs, req.Endpoint)
	attrs = append(attrs, dbSystemName(req.DriverName))

	return attrs
}

// UnknownServerAddress is the endpoint recorded for a database that has a
// server when the DSN parser finds no address for it.
const UnknownServerAddress = "unknown"

// appendServerAttrs appends server.address, network.transport and server.port
// for an endpoint in the form dsnparse.DSNInfo.Endpoint returns: "host:port"
// or "host" for TCP, "udp://host:port" for UDP, and "unix://path" or
// "pipe://path" for a Unix domain socket or a named pipe. A socket or pipe
// gets no server.port, as the semantic conventions say only server.address
// makes sense for them. An empty endpoint is an in-process database such as
// SQLite, which has no server, so nothing is appended. UnknownServerAddress
// gets no transport, since nothing is known about the connection.
func appendServerAttrs(attrs []attribute.KeyValue, endpoint string) []attribute.KeyValue {
	switch endpoint {
	case "":
		return attrs
	case UnknownServerAddress:
		return append(attrs, semconv.ServerAddress(endpoint))
	}

	transport := semconv.NetworkTransportTCP
	if scheme, addr, ok := strings.Cut(endpoint, "://"); ok {
		switch scheme {
		case "unix":
			return append(attrs, semconv.ServerAddress(addr), semconv.NetworkTransportUnix)
		case "pipe":
			return append(attrs, semconv.ServerAddress(addr), semconv.NetworkTransportPipe)
		case "udp":
			transport = semconv.NetworkTransportUDP
			endpoint = addr
		}
	}

	host, portStr, err := net.SplitHostPort(endpoint)
	if err != nil {
		host, portStr = endpoint, ""
	}
	attrs = append(attrs, semconv.ServerAddress(host), transport)
	// net.SplitHostPort does not check the range of the port.
	if port, convErr := strconv.ParseUint(portStr, 10, 16); convErr == nil && port > 0 {
		attrs = append(attrs, semconv.ServerPort(int(port)))
	}
	return attrs
}

// SpanName returns the name the database semantic conventions give a client
// span, "{db.operation.name} {target}". The target is db.namespace: the
// instrumentation does not parse the collection out of the query text.
// Without a namespace the name is the operation alone; without an operation,
// the namespace alone, and without either, db.system.name.
func SpanName(req DatabaseSqlRequest) string {
	switch {
	case req.OpType != "" && req.DbName != "":
		return req.OpType + " " + req.DbName
	case req.OpType != "":
		return req.OpType
	case req.DbName != "":
		return req.DbName
	default:
		return dbSystemName(req.DriverName).Value.AsString()
	}
}

// dbSystemName maps a database/sql driver name to db.system.name.
func dbSystemName(driverName string) attribute.KeyValue {
	switch driverName {
	case "mysql", "mariadb":
		return semconv.DBSystemNameMySQL
	case "postgres", "postgresql", "pgx", "lib/pq":
		return semconv.DBSystemNamePostgreSQL
	case "sqlite3", "sqlite":
		return semconv.DBSystemNameSQLite
	case "clickhouse":
		return semconv.DBSystemNameClickHouse
	case "godror", "oracle", "oci8", "go-oci8":
		return semconv.DBSystemNameOracleDB
	case "mssql", "sqlserver":
		return semconv.DBSystemNameMicrosoftSQLServer
	default:
		return semconv.DBSystemNameOtherSQL
	}
}
