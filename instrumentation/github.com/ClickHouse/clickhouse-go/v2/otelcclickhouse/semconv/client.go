// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package semconv builds the attributes and names of ClickHouse client spans
// following the OpenTelemetry database semantic conventions.
package semconv

import (
	"net"
	"strconv"
	"strings"
	"unicode"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// Server describes the ClickHouse server a conn talks to.
type Server struct {
	Address   string
	Port      int
	Namespace string
}

// ServerFromAddrs returns the server of a conn configured with addrs and
// database. The address is recorded only when the conn has a single address:
// with several, the hook cannot tell which one served the call.
func ServerFromAddrs(addrs []string, database string) Server {
	s := Server{Namespace: database}
	if len(addrs) != 1 {
		return s
	}
	host, port, splitErr := net.SplitHostPort(addrs[0])
	if splitErr != nil {
		s.Address = addrs[0]
		return s
	}
	s.Address = host
	// net.SplitHostPort does not check the range of the port.
	if p, err := strconv.ParseUint(port, 10, 16); err == nil && p > 0 {
		s.Port = int(p)
	}
	return s
}

// Request describes one call to ClickHouse.
type Request struct {
	// Operation is db.operation.name, e.g. "SELECT" or "PING".
	Operation string
	// Query is db.query.text; empty for calls without a query.
	Query string
	Server
}

// ClientTraceAttrs returns the attributes of the span of req.
func ClientTraceAttrs(req Request) []attribute.KeyValue {
	// db.system.name and at most five more.
	const maxAttrs = 6
	attrs := make([]attribute.KeyValue, 0, maxAttrs)
	attrs = append(attrs, semconv.DBSystemNameClickHouse)
	if req.Operation != "" {
		attrs = append(attrs, semconv.DBOperationName(req.Operation))
	}
	if req.Query != "" {
		attrs = append(attrs, semconv.DBQueryText(req.Query))
	}
	if req.Namespace != "" {
		attrs = append(attrs, semconv.DBNamespace(req.Namespace))
	}
	if req.Address != "" {
		attrs = append(attrs, semconv.ServerAddress(req.Address))
	}
	if req.Port > 0 {
		attrs = append(attrs, semconv.ServerPort(req.Port))
	}
	return attrs
}

// ClientMetricAttrs returns the attributes of a db.client.operation.duration
// measurement of req, other than db.system.name, which the instrument adds.
// They are those of the span without db.query.text: the raw query would give
// the metric unbounded cardinality.
func ClientMetricAttrs(req Request) []attribute.KeyValue {
	// At most four, plus room for db.system.name and the two error attributes
	// that the caller appends, so that neither append grows the slice.
	const maxAttrs = 7
	attrs := make([]attribute.KeyValue, 0, maxAttrs)
	if req.Operation != "" {
		attrs = append(attrs, semconv.DBOperationName(req.Operation))
	}
	if req.Namespace != "" {
		attrs = append(attrs, semconv.DBNamespace(req.Namespace))
	}
	if req.Address != "" {
		attrs = append(attrs, semconv.ServerAddress(req.Address))
	}
	if req.Port > 0 {
		attrs = append(attrs, semconv.ServerPort(req.Port))
	}
	return attrs
}

// OperationDurationBuckets are the bucket boundaries, in seconds, that the
// database semantic conventions recommend for db.client.operation.duration.
func OperationDurationBuckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

// SpanName returns "{operation} {namespace}", or the part that is known, or
// "clickhouse" when neither is.
func SpanName(operation, namespace string) string {
	switch {
	case operation != "" && namespace != "":
		return operation + " " + namespace
	case operation != "":
		return operation
	case namespace != "":
		return namespace
	default:
		return "clickhouse"
	}
}

// ErrorAttrs returns error.type and db.response.status_code for a ClickHouse
// server exception with code, or error.type "_OTHER" when code is 0, i.e. the
// error did not come from the server.
func ErrorAttrs(code int32) []attribute.KeyValue {
	if code == 0 {
		return []attribute.KeyValue{semconv.ErrorTypeOther}
	}
	c := strconv.Itoa(int(code))
	return []attribute.KeyValue{semconv.ErrorTypeKey.String(c), semconv.DBResponseStatusCode(c)}
}

// OperationName returns the first keyword of query, upper-cased, after
// leading whitespace, parentheses and comments; "" if there is none.
func OperationName(query string) string {
	q := skipPrefix(query)
	end := strings.IndexFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && r != '_'
	})
	if end >= 0 {
		q = q[:end]
	}
	return strings.ToUpper(q)
}

// skipBlockComment returns what follows the block comment that q starts with, or
// "" if the comment is not closed. ClickHouse nests block comments.
func skipBlockComment(q string) string {
	depth := 1
	// Start after the opener, so that "/*/" does not close itself.
	for i := 2; i+1 < len(q); {
		switch q[i : i+2] {
		case "/*":
			depth++
			i += 2
		case "*/":
			depth--
			i += 2
			if depth == 0 {
				return q[i:]
			}
		default:
			i++
		}
	}
	return ""
}

func skipPrefix(q string) string {
	for {
		q = strings.TrimLeftFunc(q, func(r rune) bool { return unicode.IsSpace(r) || r == '(' })
		switch {
		case strings.HasPrefix(q, "/*"):
			q = skipBlockComment(q)
		case strings.HasPrefix(q, "--"), strings.HasPrefix(q, "//"), strings.HasPrefix(q, "#"):
			end := strings.IndexAny(q, "\r\n")
			if end < 0 {
				return ""
			}
			q = q[end:]
		default:
			return q
		}
	}
}
