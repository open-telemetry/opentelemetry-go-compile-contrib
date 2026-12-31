---
description: "Use when writing or reviewing otelc instrumentation hooks, otelc.yaml rule files, or resource detectors under instrumentation/."
applyTo: "instrumentation/**"
---

# Instrumentation Hook & Rule Invariants

See `docs/instrument-guide.md` for full examples and rationale.

## Rule Files & Cross-Instrumentation Dependencies

- `otelc.yaml` / `*.otelc.yaml` files must declare top-level `version` (minimum `otelc` version, e.g. `version: "v1.2.0"`).
- Cross-instrumentation package dependencies (e.g., HTTP routers relying on `net/http/otelchttp/server`, or loggers relying on `otelctrace`) require **both** a nested `otel.instrumentation.go` (`//go:build tools`, `package tools`) and a `stub.go` in the regular package blank-importing the dependency so `otelc` loads its rules and downstream `go mod tidy` retains it.

## Hook Signatures & Generic Targets

- **Generic target panic trap**: Never call `ictx.GetParam`, `ictx.SetParam`, `ictx.GetReturnVal`, or `ictx.SetReturnVal` when the target function or receiver is generic. It compiles cleanly and panics at runtime; accept positional `any` hook parameters instead.

```go
// Target: func GenericFunc[T any](p1 T, p2 int) (T, error)

// Avoid: compiles cleanly, panics at runtime
func BeforeGeneric(ictx hook.HookContext) { _ = ictx.GetParam(0) }

// Prefer: positional parameters
func BeforeGeneric(ictx hook.HookContext, p1 any, p2 int) {}
```

- **Variadic parameters**: Match unexported variadic element types with `...any` (not `any` or `[]any`). Use the concrete element type when exported to avoid per-call slice copies.

## Runtime Enable/Disable Gate

- Gate every instrumentation with `runtime.Instrumented(instrumentationKey)` (lowercase key, no version or slash; shared across major versions and client/server sides of the same library).
- Check `enabler.Enable()` at the top of every exported hook before allocating or mutating state.
- For paired `Before`/`After` hooks sharing a `hook.HookContext`, store enablement/state in `Before` via `ictx.SetData` (typed struct, preferred on hot paths) or `ictx.SetKeyData` and read it in `After`. Never re-call `Enable()` in `After` (mid-flight env changes desync paired bookkeeping).

```go
// Avoid: re-evaluating Enable() in After can desync paired bookkeeping
func AfterOp(ictx hook.HookContext, err error) {
	if !opEnabler.Enable() {
		return
	}
}

// Prefer: read state recorded in Before
func AfterOp(ictx hook.HookContext, err error) {
	state, ok := ictx.GetData().(*opState)
	if !ok || state == nil {
		return
	}
}
```

## Init Order, Context Propagation & Imports

- **Early `init()` safety**: Hooks invoked via `//go:linkname` can run before their own package's `init()` or `runtime.Ready()`. Initialize hook state lazily on first use and guard telemetry creation with `runtime.Ready()`.
- **Resource detectors**: Register via `runtime.RegisterResourceDetector` in `init()` only when `runtime.Instrumented(instrumentationKey)` is true; must not block and must return an empty resource with `nil` error when inapplicable.
- **Trace context & baggage propagation**:
  - Client/producer hooks must call `otel.GetTextMapPropagator().Inject` with a carrier that preserves all propagated keys (both `traceparent` and `baggage`), and server/consumer hooks must call `Extract`.
  - Do not drop extracted context in a local hook variable: if a server/consumer hook extracts trace context and baggage into `ctx`, verify that `ctx` (including baggage) actually reaches the user handler or downstream code (via `SetParam`, returned/stored context, or GLS) rather than being discarded when the hook returns.
- **GLS inheritance & incoming work**:
  - New goroutines inherit a copy of the parent's GLS trace context (`Clone()` via `runtime.newproc1`).
  - If `ctx` has no span, span creation and `trace.SpanFromContext` can fall back to GLS.
  - For incoming work (server/consumer spans, remote context extraction), check that an unrelated GLS span cannot become the parent. See `runtime.WithoutGLSFallback` and `runtime.SpanFromContextWithoutGLS` in `pkg/runtime`.
  - Do not opt out blindly: client and internal spans rely on the fallback, and nested servers (e.g., Fiber inside `net/http`) need to stay in one trace.
  - Test that with a span open on the goroutine starting a server or consumer, incoming work without trace headers does not join that span's trace.
- **Imports**: Non-hook rules (`add_file`, `imports:` on raw/call/lit/struct rules) must not add new compile-time imports to the target package — only packages already imported by the target package (plus `unsafe` for `//go:linkname` bridges) are allowed. Hook packages technically can import any library, but should stick to the target library, OpenTelemetry packages, and the Go standard library unless strictly necessary.

## Hot-Path & Telemetry

- Keep hot-path hooks and attached middleware low-allocation: cache tracers/meters and static attributes, pre-allocate `[]attribute.KeyValue` with capacity (`make([]attribute.KeyValue, 0, n)`), reuse `metric.WithAttributeSet(...)` where possible, and guard expensive attribute building behind `span.IsRecording()`, `instrument.Enabled(ctx)`, or `runtime.Logger().Enabled(ctx, slog.LevelDebug)`.
- Prefer typed structs in `ictx.SetData`, injected files, `//go:linkname`, or `add_struct_fields` over `reflect` or global tracking maps on hot paths; if an object-keyed global cache is unavoidable, bound its lifetime (e.g., `weak.Pointer` + `runtime.AddCleanup`).
