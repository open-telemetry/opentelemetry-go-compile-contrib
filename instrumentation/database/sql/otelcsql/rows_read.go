//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sql

import _ "unsafe"

// Fail the build if a private rule target disappears or changes signature.
var (
	_ func(*Rows) (bool, bool) = (*Rows).nextLocked
	_ func(*Rows, error) error = (*Rows).close
)

// otelcRowsRead is implemented by rowsspan.Read. Importing the SQL
// instrumentation here would create a cycle.
type otelcRowsRead interface {
	Next()
	Row()
	Attempted() bool
	End(error)
}

//go:linkname otelcAttachRowsRead
func otelcAttachRowsRead(rs *Rows, read any) {
	rs.closemu.Lock()
	defer rs.closemu.Unlock()
	// Cancellation can precede the query after-hook. A later Next still
	// reports a failed read, even when the driver has already closed.
	if !rs.closed || rs.contextDone.Load() != nil || rs.lasterr != nil {
		rs.otelcRead = read
	}
}

// otelcTakeRead runs with closemu held, before close defers its unlock.
// Only the call that closes the rows can take an active read. Snapshot the
// cancellation here so cancellation during driver teardown cannot change it.
func (rs *Rows) otelcTakeRead(cause error) (otelcRowsRead, error) {
	// Next owns a terminal EOF even if awaitDone reaches close first.
	if rs.otelcHitEOF {
		return nil, nil
	}
	r, _ := rs.otelcRead.(otelcRowsRead)
	if r == nil {
		return nil, nil
	}
	if e := rs.contextDone.Load(); e != nil {
		cause = *e
	}
	if !rs.closed && !r.Attempted() && cause != nil {
		// Keep an unread canceled result for a possible first Next.
		return nil, nil
	}
	rs.otelcRead = nil
	if rs.closed {
		return nil, nil
	}
	return r, cause
}

// Next has closed the rows and is about to set hitEOF. As in Rows.Err,
// ignore a concurrent cancellation but preserve any driver Close error.
func (rs *Rows) otelcEndEOF() {
	rs.closemu.Lock()
	r, _ := rs.otelcRead.(otelcRowsRead)
	rs.otelcRead = nil
	rs.closemu.Unlock()
	if r != nil {
		rs.otelcEndRead(r, nil)
	}
}

// Next may see cancellation before reaching nextLocked. If close is still
// pending, leave the attempted read for close to finish.
func (rs *Rows) otelcFirstNext() {
	rs.closemu.Lock()
	r, _ := rs.otelcRead.(otelcRowsRead)
	if r == nil || r.Attempted() {
		rs.closemu.Unlock()
		return
	}
	r.Next()
	if !rs.closed {
		rs.closemu.Unlock()
		return
	}
	rs.otelcRead = nil
	var cause error
	if e := rs.contextDone.Load(); e != nil {
		cause = *e
	}
	rs.closemu.Unlock()
	rs.otelcEndRead(r, cause)
}

// The injected defer is registered before close's closemu unlock defer.
// Defers run in reverse order, so the tracer runs outside closemu.
// Once closed, lasterr is immutable and includes the driver Close result.
func (rs *Rows) otelcEndRead(r otelcRowsRead, cause error) {
	if rs.lasterr != nil {
		cause = rs.lasterr
	}
	// A span processor panic must not escape into database/sql.
	defer func() {
		if err := recover(); err != nil {
			println("failed to end database/sql rows span")
		}
	}()
	r.End(cause)
}
