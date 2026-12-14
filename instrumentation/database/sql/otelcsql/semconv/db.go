// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"context"
	"net"
	"strconv"
	"strings"
	"unicode"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"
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
	attrs = appendServerAttrs(attrs, req.Endpoint, true)
	attrs = append(attrs, dbSystemName(req.DriverName))

	return attrs
}

// maxMetricAttrs is the maximum number of attributes emitted on
// db.client.operation.duration: db.system.name, db.operation.name, db.namespace,
// server.address, server.port, and error.type.
const maxMetricAttrs = 6

// operationDurationBucketBoundaries returns the recommended explicit bucket
// boundaries (in seconds) for db.client.operation.duration.
func operationDurationBucketBoundaries() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

// ClientMetrics holds database/sql client metric instruments.
type ClientMetrics struct {
	operationDuration dbconv.ClientOperationDuration
}

// NewClientMetrics creates database/sql client metrics using meter.
// A nil meter yields no-op metrics.
func NewClientMetrics(meter metric.Meter) ClientMetrics {
	if meter == nil {
		return ClientMetrics{}
	}
	duration, err := dbconv.NewClientOperationDuration(
		meter,
		metric.WithExplicitBucketBoundaries(operationDurationBucketBoundaries()...),
	)
	if err != nil {
		otel.Handle(err)
		return ClientMetrics{}
	}
	return ClientMetrics{operationDuration: duration}
}

// DBClientOperationMetricAttrs returns low-cardinality attributes for the
// db.client.operation.duration histogram. High-cardinality fields such as
// db.query.text and raw DSNs are omitted.
func DBClientOperationMetricAttrs(req DatabaseSqlRequest, err error) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, maxMetricAttrs)
	attrs = append(attrs, dbSystemName(req.DriverName))
	if req.OpType != "" {
		attrs = append(attrs, semconv.DBOperationName(req.OpType))
	}
	if req.DbName != "" {
		attrs = append(attrs, semconv.DBNamespace(req.DbName))
	}
	attrs = appendServerAttrs(attrs, req.Endpoint, false)
	if err != nil {
		attrs = append(attrs, semconv.ErrorType(err))
	}
	return attrs
}

// RecordOperationDuration records the duration of a database client operation in seconds.
//
//nolint:contextcheck // falls back to context.Background when a caller passes nil
func (m ClientMetrics) RecordOperationDuration(
	ctx context.Context,
	seconds float64,
	req DatabaseSqlRequest,
	err error,
) {
	if m.operationDuration.Inst() == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	attrs := DBClientOperationMetricAttrs(req, err)
	m.operationDuration.RecordSet(ctx, seconds, attribute.NewSet(attrs...))
}

// UnknownServerAddress is the endpoint recorded for a database that has a
// server when the DSN parser finds no address for it.
const UnknownServerAddress = "unknown"

// appendServerAttrs appends server.address, optionally network.transport, and
// server.port for an endpoint in the form dsnparse.DSNInfo.Endpoint returns:
// "host:port" or "host" for TCP, "udp://host:port" for UDP, and "unix://path"
// or "pipe://path" for a Unix domain socket or a named pipe. A socket or pipe
// gets no server.port, as the semantic conventions say only server.address
// makes sense for them. An empty endpoint is an in-process database such as
// SQLite, which has no server, so nothing is appended. UnknownServerAddress
// gets no transport, since nothing is known about the connection.
func appendServerAttrs(attrs []attribute.KeyValue, endpoint string, includeTransport bool) []attribute.KeyValue {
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
			attrs = append(attrs, semconv.ServerAddress(addr))
			if includeTransport {
				attrs = append(attrs, semconv.NetworkTransportUnix)
			}
			return attrs
		case "pipe":
			attrs = append(attrs, semconv.ServerAddress(addr))
			if includeTransport {
				attrs = append(attrs, semconv.NetworkTransportPipe)
			}
			return attrs
		case "udp":
			transport = semconv.NetworkTransportUDP
			endpoint = addr
		}
	}

	host, portStr, err := net.SplitHostPort(endpoint)
	if err != nil {
		host, portStr = endpoint, ""
	}
	attrs = append(attrs, semconv.ServerAddress(host))
	if includeTransport {
		attrs = append(attrs, transport)
	}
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
