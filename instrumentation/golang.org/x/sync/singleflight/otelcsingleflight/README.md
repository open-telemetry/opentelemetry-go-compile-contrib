# golang.org/x/sync/singleflight instrumentation

Compile-time OpenTelemetry instrumentation for
[`golang.org/x/sync/singleflight`](https://pkg.go.dev/golang.org/x/sync/singleflight).

## Overview

The instrumentation hooks `(*singleflight.Group).Do` and records two
monotonic counters:

- `singleflight.total.calls` counts every `Do` call.
- `singleflight.total.executions` counts the calls whose inner function
  actually ran. For a duplicate `Do` call that waits on an in-flight leader,
  the call is counted but its function is not executed.

The two counters allow computing the execution share to see how often the
function passed to `Do` executes rather than being deduplicated.

## Execution ratio in PromQL

With the Prometheus exporter's default name translation (dots become
underscores and counters get a `_total` suffix), the execution share over a
5-minute window is:

```promql
sum(rate(singleflight_total_executions_total[5m]))
/
sum(rate(singleflight_total_calls_total[5m]))
```

If no `Do` calls occurred in the window the denominator is zero; guard it if
your query needs to avoid `NaN`:

```promql
sum(rate(singleflight_total_executions_total[5m]))
/
(sum(rate(singleflight_total_calls_total[5m])) > 0)
```

Adjust the metric names if your backend uses different Prometheus translation
settings.

## Telemetry

`singleflight.total.calls` (unit `{call}`) and
`singleflight.total.executions` (unit `{execution}`) are counters. Failed
calls and executions carry an `error.type` attribute derived with
`semconv.ErrorType`; successful ones emit no attributes.

See the [Weaver schema](../../../../../../schemas/otelc-contrib/groups/singleflight.yaml)
for the emitted contract.

## Configuration

| Environment Variable | Key |
| :--- | :--- |
| `OTEL_GO_ENABLED_INSTRUMENTATIONS` | `singleflight` |
| `OTEL_GO_DISABLED_INSTRUMENTATIONS` | `singleflight` |

The instrumentation key is `singleflight` and is enabled by default unless
`OTEL_SDK_DISABLED=true` or an allowlist excludes it.

## Usage

Import the module in your `otel.instrumentation.go`:

```go
//go:build tools

package tools

import (
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/go.opentelemetry.io/otel/init"
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/singleflight/otelcsingleflight"
)
```

## Tests

```bash
# Unit
go test ./instrumentation/golang.org/x/sync/singleflight/...

# Integration (requires: make build)
go -C test test -tags=integration -run TestSingleflightClient ./integration/
```
