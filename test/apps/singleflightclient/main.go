// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal singleflight client for integration testing.
// This client is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"errors"
	"log"
	"log/slog"

	"golang.org/x/sync/singleflight"
)

func main() {
	var group singleflight.Group

	value, err, shared := group.Do("key", func() (any, error) {
		return "value", nil
	})
	if err != nil {
		log.Fatalf("singleflight Do failed: %v", err)
	}
	slog.Info("singleflight Do succeeded", "value", value, "shared", shared)

	if _, err, _ := group.Do("error", func() (any, error) {
		return nil, errors.New("boom")
	}); err == nil {
		log.Fatal("expected singleflight Do to return an error")
	}
	slog.Info("singleflight operations completed successfully")
}
