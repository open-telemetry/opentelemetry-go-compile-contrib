// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main runs one database/sql transaction under a chosen parent span.
// It imports the OTel SDK so the SDK trace instrumentation, and with it
// goroutine-local span propagation, is enabled.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"runtime"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/otel"
	_ "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	_ "go.opentelemetry.io/otelc-contrib/test/shared/testdb"
)

// How long waitForTxDone waits, and how often it checks.
const (
	txDoneTimeout = 5 * time.Second
	txDonePoll    = 10 * time.Millisecond
)

var (
	parent = flag.String("parent", "none",
		"parent of the transaction: none, explicit (span in the BeginTx context), "+
			"or implicit (span only in goroutine-local storage)")
	begin = flag.String("begin", "db", "BeginTx receiver: db or conn")
	end   = flag.String("end", "commit",
		"how the transaction ends: commit, rollback, commit-deferred-rollback, "+
			"rollback-twice, commit-twice, cancel-rollback or cancel-commit-rollback")

	statements = flag.Bool("statements", false, "run statements in the transaction before it ends")
)

func main() {
	flag.Parse()

	db, err := sql.Open("testdb", "user:pass@tcp(127.0.0.1:3306)/testdb")
	if err != nil {
		log.Fatalf("failed to open database: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	var parentSpan trace.Span
	switch *parent {
	case "none":
	case "explicit":
		ctx, parentSpan = otel.Tracer("dbclienttx").Start(ctx, "tx-parent")
	case "implicit", "implicit-ended":
		_, parentSpan = otel.Tracer("dbclienttx").Start(ctx, "tx-parent")
	default:
		log.Fatalf("unknown parent: %s", *parent)
	}

	// cancel-rollback ends the transaction by cancelling the BeginTx context.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	tx, conn := beginTx(ctx, db)
	if conn != nil {
		defer conn.Close()
	}
	if *parent == "implicit-ended" {
		parentSpan.End()
		parentSpan = nil
	}
	if *statements {
		if err = runStatements(db, tx); err != nil {
			log.Fatalf("failed to run statements: %v", err)
		}
	}
	switch *end {
	case "commit":
		err = tx.Commit()
	case "rollback":
		err = tx.Rollback()
	case "commit-deferred-rollback":
		err = commitWithDeferredRollback(tx)
	case "rollback-twice":
		if err = tx.Rollback(); err == nil {
			err = expectTxDone(tx.Rollback())
		}
	case "commit-twice":
		if err = tx.Commit(); err == nil {
			err = expectTxDone(tx.Commit())
		}
	case "cancel-rollback":
		cancel()
		if err = waitForTxDone(tx); err == nil {
			if err = expectTxDone(tx.Rollback()); err == nil {
				err = expectTxDone(tx.Rollback())
			}
		}
	case "cancel-commit-rollback":
		err = cancelCommitRollback(tx, cancel)
	default:
		log.Fatalf("unknown end: %s", *end)
	}
	if err != nil {
		log.Fatalf("failed to %s: %v", *end, err)
	}

	if parentSpan != nil {
		parentSpan.End()
	}
	slog.Info("transaction finished", "parent", *parent, "begin", *begin, "end", *end)
}

// commitWithDeferredRollback is the usual way to write a transaction: the
// deferred Rollback does nothing once Commit has succeeded.
func commitWithDeferredRollback(tx *sql.Tx) error {
	defer func() { _ = tx.Rollback() }()
	return tx.Commit()
}

// cancelCommitRollback commits on a cancelled context and then rolls back. One
// P keeps database/sql's own rollback goroutine from running before Commit, so
// Commit returns the context error rather than sql.ErrTxDone. Rollback may or
// may not win the race against that goroutine.
func cancelCommitRollback(tx *sql.Tx, cancel context.CancelFunc) error {
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(-1)
	runtime.Gosched() // start a fresh time slice
	cancel()
	if err := tx.Commit(); !errors.Is(err, context.Canceled) {
		return fmt.Errorf("want context.Canceled from Commit, got %w", err)
	}
	if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		return err
	}
	return nil
}

// expectTxDone checks that a call on a finished transaction returned
// sql.ErrTxDone.
func expectTxDone(err error) error {
	switch {
	case errors.Is(err, sql.ErrTxDone):
		return nil
	case err == nil:
		return errors.New("want sql.ErrTxDone, got nil")
	default:
		return fmt.Errorf("want sql.ErrTxDone: %w", err)
	}
}

// waitForTxDone waits until database/sql has rolled back a transaction whose
// context was cancelled. It polls with PrepareContext, which creates no span.
func waitForTxDone(tx *sql.Tx) error {
	deadline := time.Now().Add(txDoneTimeout)
	for time.Now().Before(deadline) {
		if errors.Is(prepareOnTx(tx), sql.ErrTxDone) {
			return nil
		}
		time.Sleep(txDonePoll)
	}
	return errors.New("transaction was not rolled back after its context was cancelled")
}

func prepareOnTx(tx *sql.Tx) error {
	stmt, err := tx.PrepareContext(context.Background(), "SELECT 1")
	if err != nil {
		return err
	}
	defer stmt.Close()
	return nil
}

func beginTx(ctx context.Context, db *sql.DB) (*sql.Tx, *sql.Conn) {
	switch *begin {
	case "db":
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			log.Fatalf("failed to begin tx: %v", err)
		}
		return tx, nil
	case "conn":
		conn, err := db.Conn(ctx)
		if err != nil {
			log.Fatalf("failed to get conn: %v", err)
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			log.Fatalf("failed to begin tx: %v", err)
		}
		return tx, conn
	default:
		log.Fatalf("unknown begin: %s", *begin)
		return nil, nil
	}
}

// runStatements runs statements through Tx and Stmt methods that take no
// context, then two more while another span is active: one gets that span in its
// context, the other has it only in goroutine-local storage.
func runStatements(db *sql.DB, tx *sql.Tx) error {
	if _, err := tx.Exec("INSERT INTO tx_exec VALUES (1)"); err != nil {
		return err
	}
	rows, err := tx.Query("SELECT id, name FROM tx_query")
	if err != nil {
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	var id int
	var name string
	if err = tx.QueryRow("SELECT id, name FROM tx_query_row").Scan(&id, &name); err != nil {
		return err
	}

	prepared, err := tx.Prepare("INSERT INTO tx_prepare VALUES (1)")
	if err != nil {
		return err
	}
	defer prepared.Close()
	if _, err = prepared.Exec(); err != nil {
		return err
	}

	dbStmt, err := db.Prepare("SELECT id, name FROM tx_stmt")
	if err != nil {
		return err
	}
	defer dbStmt.Close()
	if err = tx.Stmt(dbStmt).QueryRow().Scan(&id, &name); err != nil {
		return err
	}

	ctx, span := otel.Tracer("dbclienttx").Start(context.Background(), "statement-parent")
	defer span.End()
	if _, err = tx.ExecContext(ctx, "INSERT INTO tx_own_span VALUES (1)"); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO tx_active_span VALUES (1)")
	return err
}
