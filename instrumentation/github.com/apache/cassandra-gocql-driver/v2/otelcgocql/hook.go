// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package gocql

import (
	"context"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	gocql "github.com/apache/cassandra-gocql-driver/v2"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	gocqlsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql"
	instrumentationKey  = "gocql"
)

type gocqlEnabler struct{}

func (g gocqlEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var enabler = gocqlEnabler{}

type otelObserver struct {
	userQuery   gocql.QueryObserver
	userBatch   gocql.BatchObserver
	userConnect gocql.ConnectObserver
	tracer      trace.Tracer
	tracerOnce  sync.Once
}

func newOtelObserver(
	userQuery gocql.QueryObserver,
	userBatch gocql.BatchObserver,
	userConnect gocql.ConnectObserver,
) *otelObserver {
	return &otelObserver{
		userQuery:   userQuery,
		userBatch:   userBatch,
		userConnect: userConnect,
	}
}

// getTracer returns the observer's tracer, looking it up on first use. A session
// can be created during package initialization, before the OpenTelemetry API
// is usable.
func (o *otelObserver) getTracer() trace.Tracer {
	o.tracerOnce.Do(func() {
		if o.tracer == nil {
			o.tracer = otel.GetTracerProvider().Tracer(
				instrumentationName,
				trace.WithInstrumentationVersion(runtime.ModuleVersion()),
			)
		}
	})
	return o.tracer
}

func (o *otelObserver) ObserveQuery(ctx context.Context, q gocql.ObservedQuery) {
	if runtime.Ready() && enabler.Enable() {
		o.recordQuerySpan(ctx, q)
	}
	if o.userQuery != nil {
		o.userQuery.ObserveQuery(ctx, q)
	}
}

func (o *otelObserver) ObserveBatch(ctx context.Context, b gocql.ObservedBatch) {
	if runtime.Ready() && enabler.Enable() {
		o.recordBatchSpan(ctx, b)
	}
	if o.userBatch != nil {
		o.userBatch.ObserveBatch(ctx, b)
	}
}

func (o *otelObserver) ObserveConnect(oc gocql.ObservedConnect) {
	if runtime.Ready() && enabler.Enable() {
		o.recordConnectSpan(oc)
	}
	if o.userConnect != nil {
		o.userConnect.ObserveConnect(oc)
	}
}

type clientObservation struct {
	spanName    string
	startTime   time.Time
	endTime     time.Time
	traceAttrs  []attribute.KeyValue
	metricAttrs []attribute.KeyValue
	err         error
}

func ensureContext(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (o *otelObserver) recordClientObservation(ctx context.Context, obs clientObservation) {
	ctx = ensureContext(ctx)
	startTime := obs.startTime
	if startTime.IsZero() {
		startTime = time.Now()
	}
	endTime := obs.endTime
	if endTime.IsZero() {
		endTime = time.Now()
	}

	ctx, span := o.getTracer().Start(ctx, obs.spanName,
		trace.WithTimestamp(startTime),
		trace.WithSpanKind(trace.SpanKindClient),
	)
	defer span.End(trace.WithTimestamp(endTime))

	span.SetAttributes(obs.traceAttrs...)
	if obs.err != nil {
		span.RecordError(obs.err)
		span.SetAttributes(otelsemconv.ErrorType(obs.err))
		span.SetStatus(codes.Error, obs.err.Error())
	}

	recordDuration(ctx, startTime, endTime, obs.metricAttrs, obs.err)
}

func (o *otelObserver) recordQuerySpan(ctx context.Context, q gocql.ObservedQuery) {
	opName := parseOpName(q.Statement)
	req := gocqlsemconv.QueryRequest{
		OpName:    opName,
		Statement: q.Statement,
		Keyspace:  q.Keyspace,
	}
	if q.Host != nil {
		req.Host = q.Host.ConnectAddress()
		req.Port = q.Host.Port()
	}
	o.recordClientObservation(ctx, clientObservation{
		spanName:    querySpanName(opName, q.Keyspace),
		startTime:   q.Start,
		endTime:     q.End,
		traceAttrs:  gocqlsemconv.QueryClientTraceAttrs(req),
		metricAttrs: gocqlsemconv.QueryClientMetricAttrs(req),
		err:         q.Err,
	})
}

func (o *otelObserver) recordBatchSpan(ctx context.Context, b gocql.ObservedBatch) {
	req := gocqlsemconv.BatchRequest{
		Statement: strings.Join(b.Statements, "; "),
		BatchSize: len(b.Statements),
		Keyspace:  b.Keyspace,
	}
	if b.Host != nil {
		req.Host = b.Host.ConnectAddress()
		req.Port = b.Host.Port()
	}
	o.recordClientObservation(ctx, clientObservation{
		spanName:    batchSpanName(b.Keyspace),
		startTime:   b.Start,
		endTime:     b.End,
		traceAttrs:  gocqlsemconv.BatchClientTraceAttrs(req),
		metricAttrs: gocqlsemconv.BatchClientMetricAttrs(req),
		err:         b.Err,
	})
}

func (o *otelObserver) recordConnectSpan(oc gocql.ObservedConnect) {
	req := gocqlsemconv.ConnectRequest{}
	if oc.Host != nil {
		req.Host = oc.Host.ConnectAddress()
		req.Port = oc.Host.Port()
	}
	o.recordClientObservation(context.Background(), clientObservation{
		spanName:    connectSpanName(req.Host, req.Port),
		startTime:   oc.Start,
		endTime:     oc.End,
		traceAttrs:  gocqlsemconv.ConnectClientTraceAttrs(req),
		metricAttrs: gocqlsemconv.ConnectClientMetricAttrs(req),
		err:         oc.Err,
	})
}

func querySpanName(opName, keyspace string) string {
	if opName != "" && keyspace != "" {
		return opName + " " + keyspace
	}
	if opName != "" {
		return opName
	}
	if keyspace != "" {
		return keyspace
	}
	return "cassandra"
}

func batchSpanName(keyspace string) string {
	if keyspace != "" {
		return "BATCH " + keyspace
	}
	return "BATCH"
}

func connectSpanName(host net.IP, port int) string {
	if len(host) > 0 {
		addr := host.String()
		// Same range as server.port, so the name never shows a port the span leaves out.
		if port > 0 && port <= math.MaxUint16 {
			return "CONNECT " + net.JoinHostPort(addr, strconv.Itoa(port))
		}
		return "CONNECT " + addr
	}
	return "CONNECT"
}

func parseOpName(stmt string) string {
	stmt = stripLeadingComments(stmt)
	if stmt == "" {
		return ""
	}
	fields := strings.Fields(stmt)
	if len(fields) > 0 {
		return strings.ToUpper(fields[0])
	}
	return ""
}

func stripLeadingComments(stmt string) string {
	for {
		stmt = strings.TrimSpace(stmt)
		if strings.HasPrefix(stmt, "/*") {
			// Search after the opener, so that "/*/" does not close itself.
			_, rest, ok := strings.Cut(stmt[2:], "*/")
			if !ok {
				return ""
			}
			stmt = rest
			continue
		}
		if strings.HasPrefix(stmt, "--") || strings.HasPrefix(stmt, "//") {
			end := strings.IndexAny(stmt, "\r\n")
			if end == -1 {
				return ""
			}
			stmt = stmt[end:]
			continue
		}
		break
	}
	return stmt
}

// BeforeNewSession is invoked before gocql.NewSession creates a session from a
// ClusterConfig. This is the single entry point for wrapping the observers:
// ClusterConfig.CreateSession() delegates to NewSession(*cfg), so every session,
// however it is constructed, passes through here with the caller's final
// observer configuration.
func BeforeNewSession(ictx hook.HookContext, cfg gocql.ClusterConfig) {
	if !enabler.Enable() {
		return
	}
	wrapClusterConfig(&cfg)
	ictx.SetParam(0, cfg)
}

func wrapClusterConfig(cfg *gocql.ClusterConfig) {
	if cfg == nil {
		return
	}
	if _, ok := cfg.QueryObserver.(*otelObserver); ok {
		return
	}
	obs := newOtelObserver(cfg.QueryObserver, cfg.BatchObserver, cfg.ConnectObserver)
	cfg.QueryObserver = obs
	cfg.BatchObserver = obs
	cfg.ConnectObserver = obs
}
