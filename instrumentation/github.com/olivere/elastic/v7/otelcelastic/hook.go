// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package v7 provides compile-time OpenTelemetry instrumentation for
// github.com/olivere/elastic/v7.
//
// (*Client).PerformRequest is the shared HTTP path for Search, Index, Bulk,
// Delete, and the rest of the public client API. Each call becomes one CLIENT
// span named "{operation} {index}" with db.system.name=elasticsearch.
//
// Sniff and healthcheck in NewClient do not use PerformRequest. They call
// the inner http.Client directly, so they stay as net/http client spans.
// NewSimpleClient skips those loops.
//
// The request context is replaced with one that carries the new span and
// suppresses net/http client spans so the datastore hop is not duplicated
// as a generic GET/POST. The host is chosen inside PerformRequest after
// this hook runs, so this span does not set server.address or url.full.
//
// Bulk and mget spans carry db.operation.batch.size, counted from the body
// that BulkService and MgetService pass to PerformRequest. A Get of a
// missing document (404 with "found":false) is not recorded as an error,
// the same way olivere's Exists ignores 404.
//
// Each call also records db.client.operation.duration, whether or not its
// span is sampled. The index is left out of the measurement: applications
// create indexes over time, such as one per day, and each would add a time
// series.
package v7

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/olivere/elastic/v7"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/semconv/v1.37.0/dbconv"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	esemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/olivere/elastic/v7/otelcelastic/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/olivere/elastic/v7/otelcelastic"
	instrumentationKey  = "elastic"

	// ctxParamIndex is PerformRequest's context argument (receiver is 0).
	// otelc matches BeforePerformRequest's remaining params to the target
	// at inject time, so a signature change fails the instrumented build.
	ctxParamIndex = 1

	opGet  = "get"
	opBulk = "bulk"
	opMget = "mget"
)

var (
	logger   = runtime.Logger()
	tracer   trace.Tracer
	initOnce sync.Once
)

//nolint:gochecknoglobals // created once, by initInstrumentation
var operationDuration dbconv.ClientOperationDuration

type elasticEnabler struct{}

func (elasticEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = elasticEnabler{}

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
		logger.Info("olivere/elastic v7 client instrumentation initialized")
	})
}

type hookData struct {
	ctx          context.Context
	span         trace.Span
	start        time.Time
	operation    string
	ignoreErrors []int
}

// BeforePerformRequest runs before (*Client).PerformRequest.
func BeforePerformRequest(
	ictx hook.HookContext,
	_ *elastic.Client,
	ctx context.Context,
	opt elastic.PerformRequestOptions,
) {
	if !runtime.Ready() {
		return
	}
	if !enabler.Enable() {
		logger.Debug("olivere/elastic instrumentation disabled")
		return
	}
	initInstrumentation()

	if ctx == nil {
		ctx = context.Background()
	}

	operation, index := parseElasticPath(opt.Method, opt.Path)
	req := esemconv.Request{
		Method:    opt.Method,
		Path:      opt.Path,
		Operation: operation,
		Index:     index,
		BatchSize: batchSize(operation, opt.Body),
	}
	start := time.Now()
	ctx, span := tracer.Start(ctx,
		esemconv.SpanName(operation, index),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(esemconv.ClientTraceAttrs(req)...),
	)
	ictx.SetData(&hookData{
		ctx:          ctx,
		span:         span,
		start:        start,
		operation:    operation,
		ignoreErrors: opt.IgnoreErrors,
	})
	ctx = runtime.SuppressHTTPClientInstrumentation(ctx)
	ictx.SetParam(ctxParamIndex, ctx)

	logger.Debug("BeforePerformRequest",
		"method", opt.Method,
		"path", opt.Path,
		"operation", operation,
		"index", index,
	)
}

// AfterPerformRequest runs after (*Client).PerformRequest, records its duration
// and ends the span.
func AfterPerformRequest(ictx hook.HookContext, resp *elastic.Response, err error) {
	data, ok := ictx.GetData().(*hookData)
	if !ok || data == nil || data.span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("AfterPerformRequest: no span from before hook")
		return
	}
	span := data.span
	defer span.End()

	status := 0
	if resp != nil && resp.StatusCode > 0 {
		status = resp.StatusCode
	}

	var attrs []attribute.KeyValue
	if err != nil {
		var esErr *elastic.Error
		if errors.As(err, &esErr) && esErr.Status > 0 {
			status = esErr.Status
		}
		if !isDocNotFound(data.operation, esErr) {
			span.RecordError(err)
			attrs = append(attrs, errorType(status, err))
			span.SetStatus(codes.Error, err.Error())
		}
		logger.Debug("AfterPerformRequest error", "error", err)
	} else if status >= 400 && !slices.Contains(data.ignoreErrors, status) {
		attrs = append(attrs, errorType(status, nil))
		span.SetStatus(codes.Error, "")
	}

	if status > 0 {
		attrs = append(attrs, semconv.DBResponseStatusCode(strconv.Itoa(status)))
	}
	span.SetAttributes(attrs...)

	attrs = append(attrs, semconv.DBSystemNameElasticsearch)
	if data.operation != "" {
		attrs = append(attrs, semconv.DBOperationName(data.operation))
	}
	// The context holds the span, which lets the SDK attach an exemplar.
	operationDuration.RecordSet(
		data.ctx,
		time.Since(data.start).Seconds(),
		attribute.NewSet(attrs...),
	)
}

// errorType returns the error.type of a failed request. A request that got an
// error response from the cluster is classified by its status code, which
// db.response.status_code also records, as the Elasticsearch semantic
// conventions ask. A request that got no response is classified by the type of
// err.
func errorType(status int, err error) attribute.KeyValue {
	if status >= http.StatusBadRequest {
		return semconv.ErrorTypeKey.String(strconv.Itoa(status))
	}
	return semconv.ErrorType(err)
}

// isDocNotFound reports whether esErr is Elasticsearch's answer to a Get of
// a missing document: status 404 with a {"found":false} body, which olivere
// turns into an Error without details. Callers handle it with
// elastic.IsNotFound, and Exists ignores the same 404. A 404 with details,
// such as index_not_found_exception, is still an error.
func isDocNotFound(operation string, esErr *elastic.Error) bool {
	return operation == opGet && esErr != nil &&
		esErr.Status == http.StatusNotFound && esErr.Details == nil
}

// batchSize returns the number of operations in a bulk or mget request, or
// 0 when the body is not the shape BulkService or MgetService sends.
func batchSize(operation string, body any) int {
	switch operation {
	case opBulk:
		if s, ok := body.(string); ok {
			return countBulkActions(s)
		}
	case opMget:
		if m, ok := body.(map[string]any); ok {
			if docs, isSlice := m["docs"].([]any); isSlice {
				return len(docs)
			}
		}
	}
	return 0
}

// countBulkActions counts the actions in an NDJSON bulk body. Each action
// line is followed by one source line, except for delete. The scan does not
// allocate or decode JSON.
func countBulkActions(body string) int {
	n := 0
	expectSource := false
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if expectSource {
			expectSource = false
			continue
		}
		n++
		expectSource = !strings.HasPrefix(line, `{"delete"`)
	}
	return n
}

// parseElasticPath extracts the Elasticsearch operation and target index from
// a REST method + path. The first path segment that does not start with '_'
// is the index. The operation comes from a later '_'-prefixed action
// (search, bulk, …) or, for document routes (/_doc, /_create), from the
// HTTP method.
func parseElasticPath(method, path string) (operation, index string) {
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

func operationFrom(method string, segs []string) string {
	method = strings.ToUpper(strings.TrimSpace(method))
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
		return opGet
	case "DELETE":
		return "delete"
	default:
		// PUT is a full index. POST is index with an auto-id.
		// Elasticsearch _doc does not use other methods.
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
		return opGet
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
	"search":          "search",
	"msearch":         "msearch",
	"bulk":            opBulk,
	"count":           "count",
	"update":          "update",
	"update_by_query": "update_by_query",
	"delete_by_query": "delete_by_query",
	"mget":            opMget,
	"refresh":         "refresh",
	"flush":           "flush",
	"mapping":         "mapping",
	"settings":        "settings",
	"aliases":         "aliases",
	"scroll":          "scroll",
	"explain":         "explain",
	"validate":        "validate",
}

// knownClusterSubs is the second (or later) path segment after a leading
// '_' cluster-style prefix. Dynamic ids such as /_tasks/{id} stay out.
var knownClusterSubs = map[string]struct{}{
	"health":        {},
	"stats":         {},
	"info":          {},
	"settings":      {},
	"state":         {},
	"http":          {},
	"allocation":    {},
	"pending_tasks": {},
	"reroute":       {},
	"hot_threads":   {},
	"usage":         {},
	"nodes":         {},
	"plugins":       {},
	"ingest":        {},
	"indices":       {},
}
