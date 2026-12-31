---
description: "Use when modifying or reviewing Weaver schemas, semconv helpers, metadata.yaml, or .semconv-version."
applyTo: "schemas/otelc-contrib/**,instrumentation/**/semconv/**,instrumentation/**/metadata.yaml,.semconv-version"
---

# Semantic Conventions & Schema Registry Invariants

See `docs/semantic-conventions.md` for full workflow details.

## Version Pinning & Conformance

- `.semconv-version` is the single source of truth. `schemas/otelc-contrib/registry_manifest.yaml` (`upstream-v<VERSION>[model]`) and all `go.opentelemetry.io/otel/semconv/v...` imports must match it exactly.
- Check emitted spans, metrics, and attributes against the OpenTelemetry semantic conventions at `.semconv-version`:
  - **Required & Conditionally Required attributes**: Verify attributes such as `error.type` on failure, `db.response.status_code` on DB errors when available, and `server.address` / `server.port`.
  - **Span names & cardinality**: Derive semconv-governed span names strictly from the spec rule (no extra product/protocol prefixes; never raw SQL, IDs, URLs, or query strings). Never add unbounded/high-cardinality attributes (`user.id`, `request.id`, `session.id`) to metrics.
  - **Error status rules**: Confirm domain rules (e.g., HTTP server 5xx sets `codes.Error` while 4xx does not; failed DB operations set `codes.Error`).
  - **Standard metrics & naming**: Counter/UpDownCounter names must not end with `_total`, and duration histograms must use seconds (`s`). Before flagging a missing standard metric (e.g., `db.client.operation.duration`, `http.server.request.duration`), check `schemas/otelc-contrib/groups/` and `docs/genai-compatibility-matrix.md` to confirm the package is not intentionally trace-only.
- **Looking up upstream specs** (when local `.deps/`, web fetch, or GitHub MCP access to `open-telemetry/semantic-conventions` at `refs/tags/<VERSION>` is available; read `<VERSION>` from `.semconv-version`):
  - Start at `https://github.com/open-telemetry/semantic-conventions/blob/<VERSION>/docs/README.md` (`docs/README.md`) to find the normative spec by domain (`docs/http/`, `docs/database/`, `docs/messaging/`, `docs/gen-ai/`, `docs/rpc/`, etc.) or signal (`docs/general/metrics.md`, `docs/general/trace.md`, `docs/resource/README.md`).
  - Check `https://github.com/open-telemetry/semantic-conventions/tree/<VERSION>/model/` (`model/<area>/{registry,common,spans,metrics}.yaml`, or locally `schemas/otelc-contrib/.deps/upstream-<VERSION>/model/` when present) for the upstream Weaver schemas defining exact attribute `ref:` IDs, types, stability, requirement levels, and units.
- When citing upstream semantic conventions in review comments, use the canonical URL pinned to `.semconv-version` (`https://github.com/open-telemetry/semantic-conventions/blob/<VERSION>/docs/<domain>/<file>.md`), never floating `main` or local `.deps/` paths.

## Schema & Metadata Completeness

- Every instrumentation module needs `schemas/otelc-contrib/groups/<library>.yaml` and an entry in `schemas/otelc-contrib/README.md` (zero-telemetry modules use `groups: []` with an explanatory comment).
- Each `type: span` or `type: metric` group must list the **full union** of emitted attributes, including conditional ones (e.g., `error.type`, `db.response.status_code`).
- Reference upstream attributes via `ref:`. Shared upstream metrics (e.g., `db.client.operation.duration`) are declared once in a shared group file (e.g., `groups/database.yaml`) and comment-linked from individual files.
- Declare library-specific attributes locally with `id:` (`type`, `stability`, `brief`, and `examples` for strings), regenerate with `make generate`, and use `go.opentelemetry.io/otelc-contrib/pkg/otelcconv` instead of raw strings.
- Telemetry-emitting `instrumentation/**/metadata.yaml` files must declare `# weaver-group:` comments and keep their generated `telemetry:` blocks in sync via `make generate`.
