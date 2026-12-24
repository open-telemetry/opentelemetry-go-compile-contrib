// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/dsnparse"
	"go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/database/sql/otelcsql"
	instrumentationKey  = "database"
	ctxParamIndex       = 1
)

var (
	logger        = runtime.Logger()
	tracer        trace.Tracer
	clientMetrics semconv.ClientMetrics //nolint:gochecknoglobals // set once by initInstrumentation, like tracer
	initOnce      sync.Once
)

// dbClientEnabler controls whether client instrumentation is enabled
type dbClientEnabler struct{}

func (n dbClientEnabler) Enable() bool {
	return runtime.Instrumented(instrumentationKey)
}

var clientEnabler = dbClientEnabler{}

// connInfo carries a connection's identity from a before hook to its after
// hook, which copies it onto the *sql.DB, *sql.Conn or *sql.Stmt being returned.
// Both ends are in this file and agree on every field, so a struct does the job
// a map with string keys did, without allocating the map or hashing its keys.
type connInfo struct {
	endpoint string
	driver   string
	dsn      string
	dbName   string
	// sql is the statement text. Only the Prepare and Tx.Stmt hooks set it.
	sql string
	// txCtx is the transaction's context. Only the Tx hooks that return a
	// statement set it.
	txCtx context.Context
}

// applyToStmt copies the connection identity onto a statement, which keeps it in
// its injected Data map for the Stmt hooks that run each time it is used.
func (c *connInfo) applyToStmt(stmt *sql.Stmt) {
	stmt.Data = map[string]string{
		"endpoint": c.endpoint,
		"sql":      c.sql,
		"driver":   c.driver,
		"dbName":   c.dbName,
	}
	stmt.DSN = c.dsn
	stmt.OtelCtx = c.txCtx
}

// queryState is what instrumentStart hands to instrumentEnd and to the BeginTx
// after hooks.
type queryState struct {
	// ctx is the context of the span instrumentStart started.
	ctx context.Context
	// parentCtx is the caller's context from before the span started. BeginTx
	// keeps it on the Tx so commit and rollback spans are siblings of begin.
	parentCtx context.Context
	// hasParent records whether parentCtx had a valid span before the begin
	// span started. It is set only for BeginTx.
	hasParent bool
	span      trace.Span
	req       semconv.DatabaseSqlRequest
	start     time.Time
}

// inProcessDriver reports whether driverName is a database that runs inside the
// application, such as SQLite. It has no server, so an empty address is the
// expected result rather than one the DSN parser failed to find.
func inProcessDriver(driverName string) bool {
	switch driverName {
	case "sqlite3", "sqlite":
		return true
	}
	return false
}

func beforeOpenInstrumentation(ictx hook.HookContext, driverName, dataSourceName string) {
	info := ParseDSN(driverName, dataSourceName)
	addr := info.Endpoint()
	if addr == "" && !inProcessDriver(driverName) {
		// Surface the omission rather than silently emitting server.address:
		// "unknown". The DSN is intentionally not logged as it may carry
		// credentials. The logger is still nil when sql.Open runs during
		// another package's initialization, before this package's variables
		// are set.
		if dataSourceName != "" && logger != nil {
			logger.Warn("could not determine server.address from DSN", "driver", driverName)
		}
		addr = semconv.UnknownServerAddress
	}
	dbName := info.DBName
	// A registered parser already knows the DSN's credential boundaries; the
	// generic fallback does not and would export password bytes.
	if dbName == "" && dataSourceName != "" && !dsnparse.HasParser(driverName) {
		dbName = ParseDbName(dataSourceName)
	}
	ictx.SetData(&connInfo{
		endpoint: addr,
		driver:   driverName,
		dsn:      dataSourceName,
		dbName:   dbName,
	})
}

func afterOpenInstrumentation(ictx hook.HookContext, db *sql.DB, err error) {
	if db == nil {
		return
	}
	info, ok := ictx.GetData().(*connInfo)
	if !ok {
		return
	}
	db.Endpoint = info.endpoint
	db.DriverName = info.driver
	db.DSN = info.dsn
	db.DbName = info.dbName
}

// resolveDriverName maps a driver.Driver instance back to the standard driver
// name (e.g. "mysql", "postgres", "sqlite3", "sqlserver") recognized by
// ParseDSN and semconv. driver.Connector exposes c.Driver() rather than its
// registered name string, so we inspect the driver's package path and type.
func resolveDriverName(d driver.Driver) string {
	if d == nil {
		return ""
	}
	dType := reflect.TypeOf(d)
	pkgPath := dType.PkgPath()
	if dType.Kind() == reflect.Pointer {
		pkgPath = dType.Elem().PkgPath()
	}
	typeStr := dType.String()

	switch {
	case strings.Contains(pkgPath, "go-sql-driver/mysql") || strings.Contains(typeStr, "MySQLDriver"):
		return "mysql"
	case strings.Contains(pkgPath, "jackc/pgx"):
		return "pgx"
	case strings.Contains(pkgPath, "lib/pq"):
		return "postgres"
	case strings.Contains(pkgPath, "mattn/go-sqlite3") || strings.Contains(pkgPath, "modernc.org/sqlite") || strings.Contains(typeStr, "SQLiteDriver") || strings.Contains(typeStr, "sqlite"):
		return "sqlite3"
	case strings.Contains(pkgPath, "microsoft/go-mssqldb") || strings.Contains(pkgPath, "denisenkom/go-mssqldb"):
		return "sqlserver"
	case strings.Contains(pkgPath, "ClickHouse/clickhouse-go"):
		return "clickhouse"
	case strings.Contains(pkgPath, "godror/godror") || strings.Contains(typeStr, "godror"):
		return "godror"
	case strings.Contains(pkgPath, "testdb") || strings.Contains(typeStr, "testdb") || strings.Contains(typeStr, "testDriver"):
		return "mysql"
	default:
		return typeStr
	}
}

func beforeOpenDBInstrumentation(ictx hook.HookContext, c driver.Connector) {
	if c == nil {
		return
	}
	driverName := ""
	if d := c.Driver(); d != nil {
		driverName = resolveDriverName(d)
	}

	// DSN()/DataSourceName() aren't part of driver.Connector; they're probed
	// structurally because only some connector implementations expose them
	// (e.g. github.com/go-sql-driver/mysql's and pgx/v5/stdlib's do not), so
	// dsn legitimately stays "" for many connector-based sql.OpenDB callers.
	dsn := ""
	type dsnGetter interface{ DSN() string }
	type dataSourceNameGetter interface{ DataSourceName() string }

	if g, ok := c.(dsnGetter); ok {
		dsn = g.DSN()
	} else if g, ok := c.(dataSourceNameGetter); ok {
		dsn = g.DataSourceName()
	}

	info := ParseDSN(driverName, dsn)
	addr := info.Endpoint()
	if addr == "" && !inProcessDriver(driverName) {
		// See beforeOpenInstrumentation.
		if dsn != "" && logger != nil {
			logger.Warn("could not determine server.address from DSN", "driver", driverName)
		}
		addr = semconv.UnknownServerAddress
	}
	dbName := info.DBName
	if dbName == "" && dsn != "" && !dsnparse.HasParser(driverName) {
		dbName = ParseDbName(dsn)
	}

	ictx.SetData(&connInfo{
		endpoint: addr,
		driver:   driverName,
		dsn:      dsn,
		dbName:   dbName,
	})
}

func afterOpenDBInstrumentation(ictx hook.HookContext, db *sql.DB) {
	afterOpenInstrumentation(ictx, db, nil)
}

func beforePingContextInstrumentation(ictx hook.HookContext, db *sql.DB, ctx context.Context) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, "ping", db.Endpoint, db.DriverName, db.DSN, db.DbName)
}

func afterPingContextInstrumentation(ictx hook.HookContext, err error) {
	instrumentEnd(ictx, err)
}

func beforePrepareContextInstrumentation(ictx hook.HookContext, db *sql.DB, ctx context.Context, query string) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	suppressSQLDriver(ictx, ctx)
	ictx.SetData(&connInfo{
		endpoint: db.Endpoint,
		sql:      query,
		driver:   db.DriverName,
		dsn:      db.DSN,
		dbName:   db.DbName,
	})
}

func afterPrepareContextInstrumentation(ictx hook.HookContext, stmt *sql.Stmt, err error) {
	if stmt == nil {
		return
	}
	if info, ok := ictx.GetData().(*connInfo); ok {
		info.applyToStmt(stmt)
	}
}

func beforeExecContextInstrumentation(
	ictx hook.HookContext,
	db *sql.DB,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, query, db.Endpoint, db.DriverName, db.DSN, db.DbName, args...)
}

func afterExecContextInstrumentation(ictx hook.HookContext, result sql.Result, err error) {
	instrumentEnd(ictx, err)
}

func beforeQueryContextInstrumentation(
	ictx hook.HookContext,
	db *sql.DB,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, query, db.Endpoint, db.DriverName, db.DSN, db.DbName, args...)
}

func afterQueryContextInstrumentation(ictx hook.HookContext, rows *sql.Rows, err error) {
	instrumentEnd(ictx, err)
	startRowsRead(ictx, rows, err)
}

func beforeTxInstrumentation(ictx hook.HookContext, db *sql.DB, ctx context.Context, opts *sql.TxOptions) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentBeginTx(ictx, ctx, db.Endpoint, db.DriverName, db.DSN, db.DbName)
}

func afterTxInstrumentation(ictx hook.HookContext, tx *sql.Tx, err error) {
	defer instrumentEnd(ictx, err)
	if tx == nil {
		return
	}
	populateTxFromBeginHook(ictx, tx)
}

// populateTxFromBeginHook copies the endpoint/driver info and the context
// instrumentStart stashed in ictx onto tx. Both BeginTx entry points
// (DB.BeginTx and Conn.BeginTx) store the same query state, so their after-hooks
// share this step.
//
// When the caller's context already has a span, that context is stored, so
// Commit/Rollback are siblings of the begin span. Otherwise the begin span's own
// context is stored so they stay in the same trace. txContext reads it back.
func populateTxFromBeginHook(ictx hook.HookContext, tx *sql.Tx) {
	st, ok := ictx.GetData().(*queryState)
	if !ok {
		return
	}
	tx.Endpoint = st.req.Endpoint
	tx.DriverName = st.req.DriverName
	tx.DSN = st.req.Dsn
	tx.DbName = st.req.DbName
	if st.hasParent {
		tx.OtelCtx = st.parentCtx
	} else if st.ctx != nil {
		// The caller had no span, so there is no parent to be a sibling of. Use
		// the begin span's context to keep commit and rollback in the same trace.
		tx.OtelCtx = st.ctx
	}
}

// instrumentBeginTx starts the begin span for both BeginTx entry points. It
// resolves the caller's parent first: once the begin span exists, a lookup on
// a context without a span returns the begin span itself from goroutine-local
// storage. A parent found only in goroutine-local storage is put in the
// context so commit and rollback still find it after it leaves that storage.
func instrumentBeginTx(
	ictx hook.HookContext,
	ctx context.Context,
	endpoint, driverName, dsn, dbName string,
) {
	parent := trace.SpanFromContext(ctx)
	hasParent := parent.SpanContext().IsValid()
	if hasParent {
		ctx = trace.ContextWithSpan(ctx, parent)
	}
	instrumentStart(ictx, ctx, "START TRANSACTION", endpoint, driverName, dsn, dbName)
	if st, ok := ictx.GetData().(*queryState); ok {
		st.hasParent = hasParent
	}
}

func beforeConnInstrumentation(ictx hook.HookContext, db *sql.DB, ctx context.Context) {
	if !clientEnabler.Enable() {
		return
	}
	if db == nil {
		return
	}
	ictx.SetData(&connInfo{
		endpoint: db.Endpoint,
		driver:   db.DriverName,
		dsn:      db.DSN,
		dbName:   db.DbName,
	})
}

func afterConnInstrumentation(ictx hook.HookContext, conn *sql.Conn, err error) {
	if conn == nil {
		return
	}
	info, ok := ictx.GetData().(*connInfo)
	if !ok {
		return
	}
	conn.Endpoint = info.endpoint
	conn.DriverName = info.driver
	conn.DSN = info.dsn
	conn.DbName = info.dbName
}

func beforeConnPingContextInstrumentation(ictx hook.HookContext, conn *sql.Conn, ctx context.Context) {
	if !clientEnabler.Enable() {
		return
	}
	if conn == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, "ping", conn.Endpoint, conn.DriverName, conn.DSN, conn.DbName)
}

func afterConnPingContextInstrumentation(ictx hook.HookContext, err error) {
	instrumentEnd(ictx, err)
}

func beforeConnPrepareContextInstrumentation(ictx hook.HookContext, conn *sql.Conn, ctx context.Context, query string) {
	if !clientEnabler.Enable() {
		return
	}
	if conn == nil {
		return
	}
	suppressSQLDriver(ictx, ctx)
	ictx.SetData(&connInfo{
		endpoint: conn.Endpoint,
		sql:      query,
		driver:   conn.DriverName,
		dsn:      conn.DSN,
		dbName:   conn.DbName,
	})
}

func afterConnPrepareContextInstrumentation(ictx hook.HookContext, stmt *sql.Stmt, err error) {
	if stmt == nil {
		return
	}
	if info, ok := ictx.GetData().(*connInfo); ok {
		info.applyToStmt(stmt)
	}
}

func beforeConnExecContextInstrumentation(
	ictx hook.HookContext,
	conn *sql.Conn,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if conn == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, query, conn.Endpoint, conn.DriverName, conn.DSN, conn.DbName, args...)
}

func afterConnExecContextInstrumentation(ictx hook.HookContext, result sql.Result, err error) {
	instrumentEnd(ictx, err)
}

func beforeConnQueryContextInstrumentation(
	ictx hook.HookContext,
	conn *sql.Conn,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if conn == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentStart(ictx, ctx, query, conn.Endpoint, conn.DriverName, conn.DSN, conn.DbName, args...)
}

func afterConnQueryContextInstrumentation(ictx hook.HookContext, rows *sql.Rows, err error) {
	instrumentEnd(ictx, err)
	startRowsRead(ictx, rows, err)
}

func beforeConnTxInstrumentation(ictx hook.HookContext, conn *sql.Conn, ctx context.Context, opts *sql.TxOptions) {
	if !clientEnabler.Enable() {
		return
	}
	if conn == nil {
		return
	}
	ctx = suppressSQLDriver(ictx, ctx)
	instrumentBeginTx(ictx, ctx, conn.Endpoint, conn.DriverName, conn.DSN, conn.DbName)
}

func afterConnTxInstrumentation(ictx hook.HookContext, tx *sql.Tx, err error) {
	defer instrumentEnd(ictx, err)
	if tx == nil {
		return
	}
	populateTxFromBeginHook(ictx, tx)
}

func beforeTxPrepareContextInstrumentation(ictx hook.HookContext, tx *sql.Tx, ctx context.Context, query string) {
	if !clientEnabler.Enable() {
		return
	}
	if tx == nil {
		return
	}
	suppressSQLDriver(ictx, ctx)
	ictx.SetData(&connInfo{
		endpoint: tx.Endpoint,
		sql:      query,
		driver:   tx.DriverName,
		dsn:      tx.DSN,
		dbName:   tx.DbName,
		txCtx:    tx.OtelCtx,
	})
}

func afterTxPrepareContextInstrumentation(ictx hook.HookContext, stmt *sql.Stmt, err error) {
	if stmt == nil {
		return
	}
	if info, ok := ictx.GetData().(*connInfo); ok {
		info.applyToStmt(stmt)
	}
}

func beforeTxStmtContextInstrumentation(ictx hook.HookContext, tx *sql.Tx, ctx context.Context, stmt *sql.Stmt) {
	if !clientEnabler.Enable() {
		return
	}
	if tx == nil || stmt == nil || stmt.Data == nil {
		return
	}
	ictx.SetData(&connInfo{
		endpoint: stmt.Data["endpoint"],
		driver:   stmt.Data["driver"],
		dsn:      stmt.DSN,
		sql:      stmt.Data["sql"],
		dbName:   stmt.Data["dbName"],
		txCtx:    tx.OtelCtx,
	})
}

func afterTxStmtContextInstrumentation(ictx hook.HookContext, stmt *sql.Stmt) {
	if stmt == nil {
		return
	}
	if info, ok := ictx.GetData().(*connInfo); ok {
		info.applyToStmt(stmt)
	}
}

func beforeTxExecContextInstrumentation(
	ictx hook.HookContext,
	tx *sql.Tx,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if tx == nil {
		return
	}
	ctx = withTxParent(suppressSQLDriver(ictx, ctx), tx.OtelCtx)
	instrumentStart(ictx, ctx, query, tx.Endpoint, tx.DriverName, tx.DSN, tx.DbName, args...)
}

func afterTxExecContextInstrumentation(ictx hook.HookContext, result sql.Result, err error) {
	instrumentEnd(ictx, err)
}

func beforeTxQueryContextInstrumentation(
	ictx hook.HookContext,
	tx *sql.Tx,
	ctx context.Context,
	query string,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if tx == nil {
		return
	}
	ctx = withTxParent(suppressSQLDriver(ictx, ctx), tx.OtelCtx)
	instrumentStart(ictx, ctx, query, tx.Endpoint, tx.DriverName, tx.DSN, tx.DbName, args...)
}

func afterTxQueryContextInstrumentation(ictx hook.HookContext, rows *sql.Rows, err error) {
	instrumentEnd(ictx, err)
	startRowsRead(ictx, rows, err)
}

func beforeTxCommitInstrumentation(ictx hook.HookContext, tx *sql.Tx) {
	if !clientEnabler.Enable() {
		return
	}
	if tx == nil {
		return
	}
	instrumentStart(ictx, txContext(tx), "COMMIT", tx.Endpoint, tx.DriverName, tx.DSN, tx.DbName)
}

func afterTxCommitInstrumentation(ictx hook.HookContext, err error) {
	// On a cancelled context Commit returns before database/sql sets its done
	// flag, so a Rollback that follows can still reach the database.
	if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		markTxDone(ictx)
	}
	instrumentEnd(ictx, err)
}

func beforeTxRollbackInstrumentation(ictx hook.HookContext, tx *sql.Tx) {
	if !clientEnabler.Enable() {
		return
	}
	// After a successful Commit or Rollback, such as with "defer tx.Rollback()",
	// the call sends nothing to the database, so there is nothing to trace.
	if tx == nil || tx.OtelDone.Load() {
		return
	}
	instrumentStart(ictx, txContext(tx), "ROLLBACK", tx.Endpoint, tx.DriverName, tx.DSN, tx.DbName)
}

// markTxDone records on the Tx that it is finished, so that a later Rollback,
// which sends nothing to the database, gets no span. The after hooks of Commit
// and Rollback call it, and their receiver is their first parameter.
// database/sql sets its done flag before calling the driver, so a driver error
// still leaves the Tx done. The exception is a Commit on a cancelled context,
// which the Commit hook leaves unmarked.
func markTxDone(ictx hook.HookContext) {
	if tx, ok := ictx.GetParam(0).(*sql.Tx); ok && tx != nil {
		tx.OtelDone.Store(true)
	}
}

// txContext returns the context BeginTx was originally called with, so that
// commit and rollback spans land in the same trace as the transaction they
// belong to. It falls back to context.Background() for a Tx that predates
// this field, e.g. one built directly by a driver in a test.
func txContext(tx *sql.Tx) context.Context {
	if tx.OtelCtx != nil {
		return tx.OtelCtx
	}
	return context.Background()
}

// withTxParent returns ctx with the span from txCtx, the context stored on the
// transaction, when ctx has no span of its own. Tx.Exec, Tx.Query and the Stmt
// methods without a context pass context.Background(), so outside a traced
// request each of their spans would otherwise start a separate trace. txCtx is
// nil for a statement that does not belong to a transaction.
func withTxParent(ctx, txCtx context.Context) context.Context {
	if ctx == nil || txCtx == nil || trace.SpanFromContext(ctx).SpanContext().IsValid() {
		return ctx
	}
	return trace.ContextWithSpan(ctx, trace.SpanFromContext(txCtx))
}

func afterTxRollbackInstrumentation(ictx hook.HookContext, err error) {
	markTxDone(ictx)
	// Rollback returns ErrTxDone when the transaction is already finished, for
	// example after database/sql rolled back because the BeginTx context was
	// cancelled. The call does nothing, so it is not a failure of the span.
	if errors.Is(err, sql.ErrTxDone) {
		err = nil
	}
	instrumentEnd(ictx, err)
}

func beforeStmtExecContextInstrumentation(
	ictx hook.HookContext,
	stmt *sql.Stmt,
	ctx context.Context,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if stmt == nil {
		return
	}
	ctx = withTxParent(suppressSQLDriver(ictx, ctx), stmt.OtelCtx)
	sql1, endpoint, driverName, dsn, dbName := "", "", "", "", ""
	if stmt.Data != nil {
		sql1, endpoint, driverName, dsn, dbName = stmt.Data["sql"], stmt.Data["endpoint"], stmt.Data["driver"], stmt.DSN, stmt.Data["dbName"]
	}
	instrumentStart(ictx, ctx, sql1, endpoint, driverName, dsn, dbName, args...)
}

func afterStmtExecContextInstrumentation(ictx hook.HookContext, result sql.Result, err error) {
	instrumentEnd(ictx, err)
}

func beforeStmtQueryContextInstrumentation(
	ictx hook.HookContext,
	stmt *sql.Stmt,
	ctx context.Context,
	args ...interface{},
) {
	if !clientEnabler.Enable() {
		return
	}
	if stmt == nil {
		return
	}
	ctx = withTxParent(suppressSQLDriver(ictx, ctx), stmt.OtelCtx)
	sql1, endpoint, driverName, dsn, dbName := "", "", "", "", ""
	if stmt.Data != nil {
		sql1, endpoint, driverName, dsn, dbName = stmt.Data["sql"], stmt.Data["endpoint"], stmt.Data["driver"], stmt.DSN, stmt.Data["dbName"]
	}
	instrumentStart(ictx, ctx, sql1, endpoint, driverName, dsn, dbName, args...)
}

func afterStmtQueryContextInstrumentation(ictx hook.HookContext, rows *sql.Rows, err error) {
	instrumentEnd(ictx, err)
	startRowsRead(ictx, rows, err)
}

func suppressSQLDriver(ictx hook.HookContext, ctx context.Context) context.Context {
	if ctx == nil || !runtime.Ready() || !clientEnabler.Enable() {
		return ctx
	}
	suppressed := runtime.SuppressSQLDriverInstrumentation(ctx)
	ictx.SetParam(ctxParamIndex, suppressed)
	return suppressed
}

func instrumentStart(
	ictx hook.HookContext,
	ctx context.Context,
	query, endpoint, driverName, dsn, dbName string,
	args ...interface{},
) {
	// A call during package initialization can come before the OpenTelemetry
	// API is usable. Starting a span then would panic inside initOnce and leave
	// tracer nil for the rest of the process.
	if !runtime.Ready() {
		return
	}
	if !clientEnabler.Enable() {
		logger.Debug("Db client instrumentation disabled")
		return
	}
	initInstrumentation()
	req := semconv.DatabaseSqlRequest{
		OpType:     semconv.OperationName(query),
		Sql:        query,
		Endpoint:   endpoint,
		DriverName: driverName,
		Dsn:        dsn,
		Params:     args,
		DbName:     dbName,
	}
	// Get trace attributes from semconv
	attrs := semconv.DbClientRequestTraceAttrs(req)

	// Start span
	spanCtx, span := tracer.Start(ctx,
		semconv.SpanName(req),
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attrs...),
	)

	ictx.SetData(&queryState{
		ctx:       spanCtx,
		parentCtx: ctx,
		span:      span,
		req:       req,
		start:     time.Now(),
	})
}

func instrumentEnd(ictx hook.HookContext, err error) {
	if ictx.GetData() == nil {
		return
	}
	st, ok := ictx.GetData().(*queryState)
	if !ok || st.span == nil {
		// The logger is nil for a call skipped during package initialization.
		if !runtime.Ready() {
			return
		}
		logger.Debug("instrumentEnd: no span from before hook")
		return
	}
	span := st.span
	defer span.End()
	if err != nil {
		span.RecordError(err)
		span.SetAttributes(otelsemconv.ErrorType(err))
		span.SetStatus(codes.Error, err.Error())
	}
	if !st.start.IsZero() {
		clientMetrics.RecordOperationDuration(st.ctx, time.Since(st.start).Seconds(), st.req, err)
	}
}

func initInstrumentation() {
	initOnce.Do(func() {
		version := runtime.ModuleVersion()
		tracer = otel.GetTracerProvider().Tracer(
			instrumentationName,
			trace.WithInstrumentationVersion(version),
		)
		meter := otel.GetMeterProvider().Meter(
			instrumentationName,
			metric.WithInstrumentationVersion(version),
			metric.WithSchemaURL(otelsemconv.SchemaURL),
		)
		clientMetrics = semconv.NewClientMetrics(meter)
		logger.Info("DB client instrumentation initialized")
	})
}
