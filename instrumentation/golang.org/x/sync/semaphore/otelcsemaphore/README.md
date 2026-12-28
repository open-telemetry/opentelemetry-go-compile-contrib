# golang.org/x/sync/semaphore instrumentation

Compile-time OpenTelemetry instrumentation for
[`golang.org/x/sync/semaphore`](https://pkg.go.dev/golang.org/x/sync/semaphore).

## Overview

The instrumentation hooks `(*semaphore.Weighted).Acquire` and records a
`semaphore.acquire.wait` histogram in seconds. The measurement spans the time
between entering `Acquire` and its return, so it covers immediate acquisitions,
waiting for capacity, and acquisitions that fail because their context was
canceled or timed out.

## Telemetry

`semaphore.acquire.wait` is a histogram in seconds. Failed acquisitions carry
an `error.type` attribute derived with `semconv.ErrorType`; successful
acquisitions emit no attributes.
See the [Weaver schema](../../../../../../schemas/otelc-contrib/groups/semaphore.yaml)
for the emitted contract.

## Configuration

| Environment Variable | Key |
| :--- | :--- |
| `OTEL_GO_ENABLED_INSTRUMENTATIONS` | `semaphore` |
| `OTEL_GO_DISABLED_INSTRUMENTATIONS` | `semaphore` |

The instrumentation key is `semaphore` and is enabled by default unless
`OTEL_SDK_DISABLED=true` or an allowlist excludes it.

## Usage

Import the module in your `otel.instrumentation.go`:

```go
//go:build tools

package tools

import (
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/go.opentelemetry.io/otel/init"
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/golang.org/x/sync/semaphore/otelcsemaphore"
)
```

## Tests

```bash
# Unit
go test ./instrumentation/golang.org/x/sync/semaphore/...

# Integration (requires: make build)
go -C test test -tags=integration -run TestSemaphoreClient ./integration/
```
