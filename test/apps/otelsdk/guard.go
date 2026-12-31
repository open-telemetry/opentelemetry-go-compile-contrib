//go:build otelcguard

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
	_ "unsafe"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Split protection from global registration to exercise both startup windows
// deterministically. This symbol is only available in the instrumented binary.
//
//go:linkname protect go.opentelemetry.io/otel/internal/global.otelcProtectTracerProvider
func protect(trace.TracerProvider)

type competingProvider struct {
	noop.TracerProvider
	sdk *sdktrace.TracerProvider
}

func (p *competingProvider) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	// Protection starts while the application's setter is delegating cached tracers.
	protect(p.sdk)
	return p.TracerProvider.Tracer(name, opts...)
}

func init() {
	mode := os.Getenv("OTELSDK_GUARD_WINDOW")
	if mode == "" {
		return
	}
	cached := otel.Tracer("cached")
	sdk := sdktrace.NewTracerProvider()
	switch mode {
	case "delegation":
		protect(sdk)
		otel.SetTracerProvider(noop.NewTracerProvider())
		otel.SetTracerProvider(sdk)
		_, span := cached.Start(context.Background(), "cached")
		fmt.Println("cached tracer recording:", span.IsRecording())
		span.End()
	case "store":
		app := &competingProvider{sdk: sdk}
		otel.SetTracerProvider(app)
		fmt.Println("competing provider installed:", otel.GetTracerProvider() == app)
	}
	os.Exit(0)
}
