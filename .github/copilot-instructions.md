# Copilot Review Instructions for opentelemetry-go-compile-contrib

This repository contains Go compile-time instrumentation modules for `otelc`, shared runtime helpers (`pkg/`), Weaver telemetry schemas (`schemas/otelc-contrib/`), and integration/e2e tests (`test/`).

## Review Focus

- **Go correctness, concurrency & resource safety**: Check for data races on shared/global hook state, nil-pointer dereferences when target libraries pass nil structs/requests/errors, error/edge-case bugs, and goroutine or memory leaks (e.g., unbounded global maps keyed by target objects instead of `ictx.SetData` or `weak.Pointer` + `runtime.AddCleanup`).
- **Modern Go (Go 1.26) beyond static lint**: `.tools/golangci.yml` already runs `modernize`, `prealloc`, `spancheck`, and related linters statically. Skip lint-level nits and flag higher-level Go 1.26 opportunities static analysis misses (e.g., `sync.OnceValue`/`sync.OnceFunc` for lazy init, `weak.Pointer` + `runtime.AddCleanup` for object-keyed caches, `errors.AsType`, allocation-free `strings.SplitSeq`/iterators on hot paths).
- **`otelc` hook safety**: Generic-target `HookContext` panics, variadic signatures, runtime enable/disable gate parity, early `init()` / `runtime.Ready()` ordering, and GLS inheritance into new goroutines.
- **Context & baggage propagation**: Verify both trace context and baggage survive across HTTP, gRPC, and messaging boundaries (never extracted into a discarded local `context.Context`), and verify incoming work without trace headers cannot inherit an unrelated GLS span.
- **Telemetry & schema contracts**: Semantic convention conformance against `.semconv-version` (low-cardinality span names, bounded metric attributes, error status rules), Weaver schema completeness, and `pkg/otelcconv` / `metadata.yaml` parity.

## What to Skip

- Formatting, Go/YAML/Markdown lint, or Apache 2.0 license-header issues already enforced by CI.
- Generated files (`pkg/otelcconv/`, generated `metadata.yaml` `telemetry:` blocks, `.pb.go`).
