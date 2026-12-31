// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package v5 provides compile-time OpenTelemetry instrumentation for
// github.com/opensearch-project/opensearch-go/v5.
//
// (*Client).Request is the shared HTTP path for Search, Index, Bulk, Delete,
// and the rest of the public client API. Each call becomes one CLIENT span
// named "{operation} {index}" with db.system.name=opensearch.
//
// Node discovery and health checks live on the transport and never reach
// Request, so they do not create OpenSearch spans. If net/http client
// instrumentation is enabled independently, it can still trace that traffic.
//
// The request context is replaced with one that carries the new span and
// suppresses net/http client spans so the datastore hop is not duplicated
// as a generic GET/POST.
package v5

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/opensearch-project/opensearch-go/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	osemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/opensearch-project/opensearch-go/v5/otelcopensearch/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/opensearch-project/opensearch-go/v5/otelcopensearch"
	instrumentationKey  = "opensearch"

	// reqParamIndex is Request's only argument. HookContext parameter indexes
	// include the receiver at 0, so req is at 1. otelc matches BeforeRequest's
	// remaining params to the target at inject time, so a signature change fails
	// the instrumented build.
	reqParamIndex = 1
)

var (
	logger   = runtime.Logger()
	tracer   trace.Tracer
	initOnce sync.Once
)

type openSearchEnabler struct{}

func (openSearchEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = openSearchEnabler{}

//nolint:gochecknoglobals // created once, by initInstrumentation
var operationDuration dbconv.ClientOperationDuration

// operationDurationBuckets returns the bucket boundaries, in seconds, that the
// database semantic conventions recommend for db.client.operation.duration.
func operationDurationBuckets() []float64 {
	return []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}
}

func initInstrumentation() {
	initOnce.Do(func() {
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(runtime.ModuleVersion()),
		)
		var err error
		operationDuration, err = dbconv.NewClientOperationDuration(meter,
			metric.WithExplicitBucketBoundaries(operationDurationBuckets()...))
		if err != nil {
			// The instrument is a no-op then, and the spans are still recorded.
			otel.Handle(err)
		}
		logger.Info("opensearch-go v5 client instrumentation initialized")
	})
}

type hookData struct {
	// ctx is the context from tracer.Start. Recording the duration with it
	// keeps the span for exemplars and the caller's values, such as baggage.
	ctx       context.Context
	span      trace.Span
	start     time.Time
	operation string
}

// BeforeRequest runs before (*Client).Request.
func BeforeRequest(
	ictx hook.HookContext,
	_ *opensearch.Client,
	req *http.Request,
) {
	if !runtime.Ready() {
		return
	}
	if !enabler.Enable() {
		logger.Debug("opensearch instrumentation disabled")
		return
	}
	if req == nil || req.URL == nil {
		return
	}
	initInstrumentation()

	ctx := req.Context()
	if ctx == nil {
		ctx = context.Background()
	}

	operation, index := parseOpenSearchPath(req.Method, req.URL.Path)
	start := time.Now()
	spanCtx, span := tracer.Start(ctx,
		osemconv.SpanName(operation, index),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(osemconv.ClientTraceAttrs(osemconv.Request{
			Method:        req.Method,
			Path:          req.URL.Path,
			Operation:     operation,
			Index:         index,
			ServerAddress: req.URL.Hostname(),
			ServerPort:    portOf(req.URL),
		})...),
	)
	ictx.SetParam(reqParamIndex, req.WithContext(runtime.SuppressHTTPClientInstrumentation(spanCtx)))
	ictx.SetData(&hookData{ctx: spanCtx, span: span, start: start, operation: operation})

	logger.Debug("BeforeRequest",
		"method", req.Method,
		"path", req.URL.Path,
		"operation", operation,
		"index", index,
	)
}

// AfterRequest runs after (*Client).Request, records its duration and ends the
// span. The duration is recorded whether or not the span is sampled. The index
// is left out of the measurement: applications create indexes over time, such
// as one per day, and each would add a time series.
func AfterRequest(ictx hook.HookContext, resp *http.Response, err error) {
	data, ok := ictx.GetData().(*hookData)
	if !ok || data == nil || data.span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("AfterRequest: no span from before hook")
		return
	}
	span := data.span
	defer span.End()

	// metricAttrs collects what the span and the measurement share.
	metricAttrs := []attribute.KeyValue{semconv.DBSystemNameOpenSearch}
	if data.operation != "" {
		metricAttrs = append(metricAttrs, semconv.DBOperationName(data.operation))
	}
	defer func() {
		operationDuration.RecordSet(
			data.ctx,
			time.Since(data.start).Seconds(),
			attribute.NewSet(metricAttrs...),
		)
	}()

	// internal/build.Request hands the hook a relative URL, so BeforeRequest
	// cannot see the host for the standard opensearchapi calls. The transport
	// fills in the node it contacts before the request goes out, so record the
	// endpoint from the request that was actually sent.
	if resp != nil && resp.Request != nil && resp.Request.URL != nil {
		if addr := resp.Request.URL.Hostname(); addr != "" {
			attrs := []attribute.KeyValue{semconv.ServerAddress(addr)}
			if p := portOf(resp.Request.URL); p > 0 {
				attrs = append(attrs, semconv.ServerPort(p))
			}
			span.SetAttributes(attrs...)
			metricAttrs = append(metricAttrs, attrs...)
		}
	}

	status := 0
	if resp != nil && resp.StatusCode > 0 {
		status = resp.StatusCode
	}

	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		errType := semconv.ErrorTypeKey.String(openSearchErrorType(err, status))
		span.SetAttributes(errType)
		metricAttrs = append(metricAttrs, errType)
		logger.Debug("AfterRequest error", "error", err)
	} else if status >= 400 {
		span.SetStatus(codes.Error, "")
		errType := semconv.ErrorTypeKey.String(strconv.Itoa(status))
		span.SetAttributes(errType)
		metricAttrs = append(metricAttrs, errType)
	}

	if status > 0 {
		code := semconv.DBResponseStatusCode(strconv.Itoa(status))
		span.SetAttributes(code)
		metricAttrs = append(metricAttrs, code)
	}
}

// openSearchErrorType returns a low-cardinality error.type value. An HTTP
// response code takes precedence over the Go error type because it is the
// database response status exposed by opensearch-go.
func openSearchErrorType(err error, status int) string {
	if status >= 400 {
		return strconv.Itoa(status)
	}
	if err != nil {
		return fmt.Sprintf("%T", err)
	}
	return "_OTHER"
}

// portOf returns the explicit port in u, or 0 when the URL uses a default
// scheme port (or has no host). Semantics follow the HTTP server.address
// conventions: default ports are omitted, not materialized. url.Parse does not
// check the range of the port, so one outside 1-65535 also yields 0.
func portOf(u *url.URL) int {
	if u == nil {
		return 0
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err == nil {
			return int(n)
		}
	}
	return 0
}

// parseOpenSearchPath extracts the OpenSearch operation and target index from
// a REST method + path. The first path segment that does not start with '_'
// is the index. The operation comes from a later '_'-prefixed action
// (search, bulk, …) or, for document routes (/_doc, /_create), from the
// HTTP method. A document route wins over the action scan when the method
// addresses a single document, because the id there can look like an action:
// GET /orders/_doc/_search is a lookup of the id "_search", not a search.
func parseOpenSearchPath(method, path string) (operation, index string) {
	path = unescapePath(path)
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	segs := splitPath(path)
	rest := segs
	if len(segs) > 0 && !strings.HasPrefix(segs[0], "_") {
		index = segs[0]
		rest = segs[1:]
	}
	return operationFrom(method, rest), index
}

func unescapePath(path string) string {
	if u, err := url.PathUnescape(path); err == nil {
		return u
	}
	return path
}

func splitPath(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	raw := strings.Split(path, "/")
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// docIDMethod reports whether method addresses a single document at
// /{index}/_doc/{id} or /{index}/_create/{id}. For those methods the trailing
// segment is a document id and may collide with an action name, so the
// document route has to be resolved before the action scan. POST carries no id
// in that position (it indexes with an auto-generated id), so the action scan
// still wins there.
func docIDMethod(method string) bool {
	switch method {
	case "GET", "HEAD", "DELETE", "PUT":
		return true
	default:
		return false
	}
}

func operationFrom(method string, segs []string) string {
	method = strings.ToUpper(strings.TrimSpace(method))
	if hasDocType(segs) && docIDMethod(method) {
		return docOperation(method, segs)
	}
	if op := lastKnownAction(segs); op != "" {
		return op
	}
	if hasDocType(segs) {
		return docOperation(method, segs)
	}
	if clusterOp := clusterStyleOp(segs); clusterOp != "" {
		return clusterOp
	}
	return methodFallback(method)
}

func lastKnownAction(segs []string) string {
	var found string
	for _, s := range segs {
		if !strings.HasPrefix(s, "_") {
			continue
		}
		if op, ok := knownActions[strings.TrimPrefix(s, "_")]; ok {
			found = op
		}
	}
	return found
}

func hasDocType(segs []string) bool {
	for _, s := range segs {
		if s == "_doc" || s == "_create" {
			return true
		}
	}
	return false
}

func docOperation(method string, segs []string) string {
	for _, s := range segs {
		if s == "_create" {
			return "create"
		}
	}
	switch method {
	case "GET", "HEAD":
		return "get"
	case "DELETE":
		return "delete"
	default:
		// PUT is a full index. POST is index with an auto-id.
		// OpenSearch _doc does not use other methods.
		return "index"
	}
}

func clusterStyleOp(segs []string) string {
	if len(segs) == 0 || !strings.HasPrefix(segs[0], "_") {
		return ""
	}
	head := strings.TrimPrefix(segs[0], "_")
	if head == "" {
		return ""
	}
	if sub := knownClusterSub(segs[1:]); sub != "" {
		return head + "." + sub
	}
	return head
}

func knownClusterSub(segs []string) string {
	for _, s := range segs {
		name := strings.TrimPrefix(s, "_")
		if _, ok := knownClusterSubs[name]; ok {
			return name
		}
	}
	return ""
}

func methodFallback(method string) string {
	switch method {
	case "HEAD":
		return "exists"
	case "PUT":
		return "create"
	case "DELETE":
		return "delete"
	case "GET":
		return "get"
	case "POST":
		return "index"
	case "":
		return ""
	default:
		return strings.ToLower(method)
	}
}

// knownActions maps the last '_' path segment of a request to db.operation.name.
// _doc / _create are handled separately because the HTTP method selects the op.
var knownActions = map[string]string{
	"search":                 "search",
	"msearch":                "msearch",
	"search_template":        "search_template",
	"render_search_template": "render_search_template",
	"bulk":                   "bulk",
	"count":                  "count",
	"update":                 "update",
	"update_by_query":        "update_by_query",
	"delete_by_query":        "delete_by_query",
	"mget":                   "mget",
	"mtermvectors":           "mtermvectors",
	"refresh":                "refresh",
	"flush":                  "flush",
	"mapping":                "mapping",
	"settings":               "settings",
	"aliases":                "aliases",
	"scroll":                 "scroll",
	"clear_scroll":           "clear_scroll",
	"explain":                "explain",
	"validate":               "validate",
	"reindex":                "reindex",
	"pit":                    "pit",
	"search_pipeline":        "search_pipeline",
	"segment_replication":    "segment_replication",
}

// knownClusterSubs is the second (or later) path segment after a leading
// '_' cluster-style prefix. Dynamic ids such as /_tasks/{id} stay out.
var knownClusterSubs = map[string]struct{}{
	"health":                 {},
	"stats":                  {},
	"info":                   {},
	"settings":               {},
	"state":                  {},
	"http":                   {},
	"allocation":             {},
	"pending_tasks":          {},
	"reroute":                {},
	"hot_threads":            {},
	"usage":                  {},
	"nodes":                  {},
	"plugins":                {},
	"ingest":                 {},
	"indices":                {},
	"tasks":                  {},
	"snapshot":               {},
	"weighted_routing":       {},
	"decommission_awareness": {},
	"remote_store":           {},
	// _cat sub-APIs are fixed names; dynamic ids stay out.
	"cluster_manager": {},
	"fielddata":       {},
	"master":          {},
	"nodeattrs":       {},
	"recovery":        {},
	"repositories":    {},
	"segments":        {},
	"shards":          {},
	"snapshots":       {},
	"templates":       {},
	"thread_pool":     {},
	"count":           {},
	"aliases":         {},
	"version":         {},
}
