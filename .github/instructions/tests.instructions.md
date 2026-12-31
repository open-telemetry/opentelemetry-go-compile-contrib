---
description: "Use when writing or reviewing unit, integration, or e2e tests under test/ or *_test.go."
applyTo: "test/**,**/*_test.go"
---

# Testing Invariants

See `docs/testing.md` for test categories and commands.

- **Runtime gate tests**: Unit tests for instrumentation enable/disable gates must use `t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", ...)` (and/or `OTEL_GO_ENABLED_INSTRUMENTATIONS`) to verify both disabled (no telemetry) and enabled behavior.
- **Field-injected packages (`database/sql`)**: The root package does not type-check uninstrumented; keep pure-logic unit tests in subpackages (`dsnparse/`, `rowsspan/`, `semconv/`) and hook tests in `test/integration/`.
- **New instrumentations**: Must include a test app in `test/apps/`, an integration test in `test/integration/`, and an entry in root `README.md` (plus `docs/genai-compatibility-matrix.md` for GenAI).
