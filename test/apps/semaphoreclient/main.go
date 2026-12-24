// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal semaphore client for integration testing.
// This client is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"time"

	"golang.org/x/sync/semaphore"
)

func main() {
	ctx := context.Background()
	sem := semaphore.NewWeighted(1)

	if err := sem.Acquire(ctx, 1); err != nil {
		log.Fatalf("immediate acquisition failed: %v", err)
	}
	slog.Info("immediate acquire succeeded")

	timeoutCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if err := sem.Acquire(timeoutCtx, 1); !errors.Is(err, context.DeadlineExceeded) {
		log.Fatalf("expected acquisition to time out, got %v", err)
	}
	slog.Info("contended acquire timed out as expected")

	sem.Release(1)
	slog.Info("semaphore operations completed successfully")
}
