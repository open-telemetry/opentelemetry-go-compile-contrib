# go-redis v8 instrumentation

Compile-time OpenTelemetry instrumentation for
[`github.com/go-redis/redis/v8`](https://github.com/redis/go-redis/tree/v8).

## Supported versions

The constructor rules target `github.com/go-redis/redis/v8`, including
`(*redis.Client).Conn` (which does not inherit client hooks in v8). Integration
tests verify client, Sentinel, Failover, Ring, and Cluster clients against the
version pinned by the [Redis v8 test app](../../../../../../test/apps/redisv8client/go.mod).

## What is instrumented

Clients created with `redis.NewClient` or `redis.NewFailoverClient` trace
commands and pipelines. `redis.NewSentinelClient` traces Sentinel commands.
`(*redis.Client).Conn` attaches hooks to pinned connections. Ring and Cluster
clients trace operations on node clients created through `redis.NewClient`.
Coverage with a custom node factory depends on how it constructs those clients.

Connection dialing, Pub/Sub subscriptions, and Pub/Sub message delivery bypass
command and pipeline tracing. Publishing with `Publish` uses the command hook.

## Telemetry

The hooks emit one `CLIENT` span for each command or pipeline handled by a node
client. A Ring or Cluster pipeline that spans multiple nodes emits one span per
node. The span name and `db.operation.name` use the command's full name, or
`pipeline` for a pipeline.

Spans set `db.system.name` to `redis`. `server.address` and `server.port`
describe the configured endpoint when available, with `network.transport=tcp`.
A client on a Unix socket reports `network.transport=unix` and the socket path
as `server.address`, without `server.port`. Clients created through
`redis.NewFailoverClient` omit `server.address` and `server.port` because the
endpoint serving a command can change.

`db.query.text` records the command name, generally preserves its first key, and
redacts later values. It redacts AUTH and HELLO credentials and EVAL script
contents. Unredacted arguments are capped at 256 bytes before the truncation
marker. Pipelines summarize up to the first ten command names. Spans record
command errors other than `redis.Nil` and redact argument values echoed in
unknown-command errors. If a pipeline returns `redis.Nil`, its span still
records the first command failure other than `redis.Nil`. The error returned
to the caller is unchanged.

This instrumentation currently emits traces only. Tracing begins once the
OpenTelemetry runtime is ready, so commands issued earlier during package
initialization run without spans. See the
[Weaver schema](../../../../../../schemas/otelc-contrib/groups/redis.yaml) for
the emitted attributes.

## Enable or disable

Redis is enabled by default under the key `redis` (case-insensitive). Add `redis`
to `OTEL_GO_ENABLED_INSTRUMENTATIONS` when using an allowlist, or add it to
`OTEL_GO_DISABLED_INSTRUMENTATIONS` to disable Redis instrumentation. The
disable list takes precedence. `OTEL_SDK_DISABLED=true` also disables Redis
instrumentation.
