# apache/cassandra-gocql-driver v2 instrumentation

Compile-time OpenTelemetry instrumentation for [`github.com/apache/cassandra-gocql-driver/v2`](https://github.com/apache/cassandra-gocql-driver).

## Overview

This module traces and measures the CQL queries, batches and connection attempts of applications that use the gocql v2 driver, without code changes. It hooks session creation and installs its own query, batch and connect observers on the cluster config.

### Hooked Functions

| Target | Hook Point | Description |
| --- | --- | --- |
| `github.com/apache/cassandra-gocql-driver/v2.NewSession` | Before | Wraps `QueryObserver`, `BatchObserver` and `ConnectObserver` on the `ClusterConfig` before the session is built. `ClusterConfig.CreateSession` calls `NewSession`, so it is covered too. |

Observers the application already set on the `ClusterConfig` keep working: the instrumentation calls them after recording its own telemetry. A config that has already been wrapped is not wrapped a second time.

## Telemetry Spans & Semantic Conventions

Spans follow the OpenTelemetry database semantic conventions (`semconv/v1.37.0`). They use the start and end times gocql reports for each observation.

| Scope | Span Name | Key Attributes |
| --- | --- | --- |
| Query | `{db.operation.name} {db.namespace}` (or just one of them, or `cassandra` if both are empty) | `db.system.name: "cassandra"`, `db.query.text`, `db.operation.name`, `db.namespace`, `server.address`, `server.port` |
| Batch | `BATCH {db.namespace}` (or `BATCH`) | `db.system.name: "cassandra"`, `db.operation.name: "BATCH"`, `db.query.text` (the statements, separated by semicolons), `db.operation.batch.size`, `db.namespace`, `server.address`, `server.port` |
| Connect | `CONNECT {server.address}:{server.port}` (or `CONNECT {server.address}`, or `CONNECT`) | `db.system.name: "cassandra"`, `db.operation.name: "CONNECT"`, `server.address`, `server.port` |

- `db.operation.name` for a query is the first keyword of the statement in upper case, after any leading `/* */`, `--` or `//` comments.
- `db.namespace` is the keyspace gocql reports for the query or batch.
- `server.address` is the host's connect address. `server.port` is only set when the port is between 1 and 65535, and the CONNECT span name leaves out a port outside that range too.
- The statement is recorded as the application passed it to gocql. Use bind markers (`?`) so that values stay out of `db.query.text`.
- Connect spans have no parent, because gocql does not pass a context to the connect observer.

On error, the span records the error event, sets `error.type` and sets the span status to `Error` with the error message.

## Metrics

Every query, batch and connect observation records `db.client.operation.duration`, a histogram in seconds with the bucket boundaries the database semantic conventions recommend (`0.001` to `10`). It is recorded whether or not the span is sampled, and each measurement covers the same time as its span.

The attributes are those of the span without `db.query.text` and `db.operation.batch.size`, to keep the cardinality bounded: `db.system.name`, `db.operation.name`, and when known `db.namespace`, `server.address` and `server.port`. A failed operation adds `error.type`.

## Enable / Disable

```bash
export OTEL_GO_ENABLED_INSTRUMENTATIONS=gocql   # allow-list mode
export OTEL_GO_DISABLED_INSTRUMENTATIONS=gocql  # disable only this library
```

Instrumentation key: `GOCQL` (case-insensitive).

## Supported Versions

- Module: `github.com/apache/cassandra-gocql-driver/v2`
- Minimum bound: **v2.0.0**

## Tests

```bash
go test -v ./instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql/...
```

The integration test, `test/integration/cassandra_client_test.go`, runs the `test/apps/cassandraclient` app against a Cassandra container, so it needs Docker. It is skipped on Windows.
