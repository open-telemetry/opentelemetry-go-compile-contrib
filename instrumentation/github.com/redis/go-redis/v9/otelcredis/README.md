# go-redis v9 instrumentation

Compile-time OpenTelemetry instrumentation for
[`github.com/redis/go-redis/v9`](https://github.com/redis/go-redis).

## Supported versions

The constructor rules target go-redis v9. Integration tests cover v9.8.0 and
v9.23.0. The rules for two client methods cover specific versions where go-redis
does not carry the hooks over itself.

| Client method | Versions with a dedicated rule |
| --- | --- |
| `(*redis.Client).Conn` | v9.0.0 through versions before v9.9.0 |
| `(*redis.Client).WithTimeout` | v9.16.0 through versions before v9.23.1 |

## What is instrumented

`redis.NewClient`, `redis.NewSentinelClient`, and `redis.NewFailoverClient`
attach command and pipeline hooks. Ring and Cluster clients are covered when
they create their node clients through `redis.NewClient`. When using a custom
node factory, coverage depends on how it constructs those clients.

## Telemetry

The hooks emit one `CLIENT` span for a command or pipeline. The span name and
`db.operation.name` use the command's full name, or `pipeline` for a pipeline.
Spans set `db.system.name` to `redis` and `network.transport` to `tcp`.
`server.address` and `server.port` describe the configured endpoint when
available. Failover clients omit both because the endpoint serving a command
can change.

`db.query.text` records the command name, generally preserves its first key, and
redacts later values. AUTH credentials and EVAL scripts are redacted. Pipelines
summarize command names only. The hooks record command errors, except for the
`redis.Nil` sentinel used for missing values.

This instrumentation currently emits traces only. It skips commands made before
the OpenTelemetry runtime is ready, including commands during package initialization.

## Enable or disable

The instrumentation key is `REDIS` (case-insensitive). Add `redis` to
`OTEL_GO_ENABLED_INSTRUMENTATIONS` when using an allowlist, or add it to
`OTEL_GO_DISABLED_INSTRUMENTATIONS` to disable Redis instrumentation.
