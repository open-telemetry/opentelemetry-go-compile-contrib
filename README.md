<div align="center">
  <img src="https://img.shields.io/badge/Go-1.25%2B-4A90E2?style=flat&logo=go" alt="Go" />
  <img src="https://img.shields.io/badge/License-Apache%202.0-4A90E2?style=flat&logo=apache" alt="License" />
  <img src="https://img.shields.io/badge/Status-Experimental-4A90E2?style=flat&logo=github" alt="Status" />
  <img src="https://img.shields.io/badge/Slack-CNCF-FF6B35?style=flat&logo=slack" alt="Slack" />
</div>

# OpenTelemetry Go Compile Contrib

This repository hosts community-contributed compile-time instrumentations and supporting runtime packages for
[`opentelemetry-go-compile-instrumentation`][otelc] (`otelc`), OpenTelemetry's compile-time instrumentation
toolchain for Go.

Separating instrumentations from the core `otelc` tool allows new libraries to be instrumented,
tested, and released independently of the compiler toolchain, and enables manifest- and registry-based discovery.

[otelc]: https://github.com/open-telemetry/opentelemetry-go-compile-instrumentation

## Supported Instrumentations

The table below lists all currently supported instrumentation packages. All packages require `otelc >= v1.2.0` (`v1.3.0` for GLS-dependent instrumentations).

| Category                  | Target Library                                                                                                                                                                                                                    | Telemetry Emitted                              |
| :------------------------ | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | :--------------------------------------------- |
| **HTTP / Web**            | [`net/http`](instrumentation/net/http/otelchttp)                                                                                                                                                                                  | Client & server spans, HTTP metrics            |
|                           | [`github.com/gin-gonic/gin`](instrumentation/github.com/gin-gonic/gin/otelcgin)                                                                                                                                                   | Server span route enrichment & errors          |
|                           | [`github.com/go-chi/chi/v5`](instrumentation/github.com/go-chi/chi/v5/otelcchi)                                                                                                                                                   | Server span route enrichment                   |
|                           | [`github.com/gorilla/mux`](instrumentation/github.com/gorilla/mux/otelcmux)                                                                                                                                                       | Server span route enrichment                   |
|                           | [`github.com/gofiber/fiber/v2`](instrumentation/github.com/gofiber/fiber/v2/otelcfiber)                                                                                                                                           | Server spans, status code, route               |
|                           | [`github.com/labstack/echo/v4`](instrumentation/github.com/labstack/echo/v4/otelcecho)                                                                                                                                            | Server span route enrichment & errors          |
| **RPC & Cloud**           | [`google.golang.org/grpc`](instrumentation/google.golang.org/grpc/otelcgrpc)                                                                                                                                                      | Client & server RPC spans and metrics          |
|                           | [`github.com/aws/aws-sdk-go-v2`](instrumentation/github.com/aws/aws-sdk-go-v2/otelcaws)                                                                                                                                           | AWS SDK client operation spans                 |
|                           | [`k8s.io/client-go`](instrumentation/k8s.io/client-go/otelcclientgo)                                                                                                                                                              | Informer event handler spans                   |
|                           | [`github.com/linode/linodego/v2`](instrumentation/github.com/linode/linodego/v2/otelclinodego)                                                                                                                                    | HTTP client spans, duration metric             |
|                           | `github.com/stripe/stripe-go` ([v81](instrumentation/github.com/stripe/stripe-go/v81/otelcstripe), [v82](instrumentation/github.com/stripe/stripe-go/v82/otelcstripe))                                                            | Client request spans, duration metric          |
| **Concurrency**           | [`golang.org/x/sync/semaphore`](instrumentation/golang.org/x/sync/semaphore/otelcsemaphore)                                                                                                                                        | Semaphore acquire-wait histogram               |
|                           | [`golang.org/x/sync/singleflight`](instrumentation/golang.org/x/sync/singleflight/otelcsingleflight)                                                                                                                              | Singleflight call and execution counters       |
| **Databases & Caches**    | [`database/sql`](instrumentation/database/sql/otelcsql)                                                                                                                                                                           | DB client & rows spans (queries, execs, txs)   |
|                           | [`github.com/jackc/pgx/v5`](instrumentation/github.com/jackc/pgx/v5/otelcpgx)                                                                                                                                                     | PostgreSQL client spans, duration histogram    |
|                           | [`github.com/redis/go-redis/v9`](instrumentation/github.com/redis/go-redis/v9/otelcredis)                                                                                                                                         | Redis client spans, duration histogram         |
|                           | `go.mongodb.org/mongo-driver` ([v1](instrumentation/go.mongodb.org/mongo-driver/mongo/otelcmongo), [v2](instrumentation/go.mongodb.org/mongo-driver/v2/mongo/otelcmongo))                                                         | MongoDB command spans, duration histogram (v2) |
|                           | [`github.com/olivere/elastic/v7`](instrumentation/github.com/olivere/elastic/v7/otelcelastic)                                                                                                                                     | Elasticsearch client spans, duration histogram |
|                           | [`github.com/opensearch-project/opensearch-go/v5`](instrumentation/github.com/opensearch-project/opensearch-go/v5/otelcopensearch)                                                                                                | OpenSearch client request spans                |
|                           | [`github.com/apache/cassandra-gocql-driver/v2`](instrumentation/github.com/apache/cassandra-gocql-driver/v2/otelcgocql)                                                                                                           | Cassandra CQL spans, duration histogram        |
|                           | [`github.com/ClickHouse/clickhouse-go/v2`](instrumentation/github.com/ClickHouse/clickhouse-go/v2/otelcclickhouse)                                                                                                                | ClickHouse client spans, duration histogram    |
| **Messaging**             | [`github.com/segmentio/kafka-go`](instrumentation/github.com/segmentio/kafka-go/otelckafka)                                                                                                                                       | Kafka producer & consumer message spans        |
|                           | [`github.com/rabbitmq/amqp091-go`](instrumentation/github.com/rabbitmq/amqp091-go/otelcamqp091)                                                                                                                                   | RabbitMQ publish & consume spans               |
| **GenAI**                 | `github.com/openai/openai-go` ([v1](instrumentation/github.com/openai/openai-go/otelcopenai), [v2](instrumentation/github.com/openai/openai-go/v2/otelcopenai), [v3](instrumentation/github.com/openai/openai-go/v3/otelcopenai)) | Client spans, tokens, streaming                |
|                           | [`github.com/anthropics/anthropic-sdk-go`](instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic)                                                                                                                 | Client message spans, tokens                   |
|                           | [`google.golang.org/genai`](instrumentation/google.golang.org/genai/otelcgenai)                                                                                                                                                   | Gemini client spans, tokens, streaming         |
| **Logging (Correlation)** | [`log`](instrumentation/log/otelclog)                                                                                                                                                                                             | Context injection into stdlib log              |
|                           | [`log/slog`](instrumentation/log/slog/otelcslog)                                                                                                                                                                                  | `trace_id` / `span_id` in slog handler         |
|                           | [`github.com/sirupsen/logrus`](instrumentation/github.com/sirupsen/logrus/otelclogrus)                                                                                                                                            | `trace_id` / `span_id` fields in logrus        |
|                           | [`go.uber.org/zap`](instrumentation/go.uber.org/zap/otelczap)                                                                                                                                                                     | `trace_id` / `span_id` fields in zap           |
| **SDK & Runtime**         | [`main` (`otel/init`)](instrumentation/go.opentelemetry.io/otel/init)                                                                                                                                                             | Automatic SDK initialization & runtime metrics |
|                           | [`go.opentelemetry.io/otel`](instrumentation/go.opentelemetry.io/otel/otelcotel)                                                                                                                                                  | Global tracer provider protection              |
|                           | [`go.opentelemetry.io/otel/sdk/trace`](instrumentation/go.opentelemetry.io/otel/sdk/trace/otelctrace)                                                                                                                             | Goroutine-local storage (GLS) span tracking    |
|                           | [`go.opentelemetry.io/otel/trace`](instrumentation/go.opentelemetry.io/otel/trace/otelctrace)                                                                                                                                     | GLS fallback for `SpanFromContext`             |

> [!NOTE]
> Some instrumentations provide separate subpackages for client/producer and server/consumer capabilities. For example, `net/http` (`otelchttp`) provides `.../otelchttp/client` and `.../otelchttp/server`, `google.golang.org/grpc` (`otelcgrpc`) provides `otelcgrpc/client` and `otelcgrpc/server`, and `github.com/segmentio/kafka-go` (`otelckafka`) provides `otelckafka/producer` and `otelckafka/consumer`. Import the specific subpackage(s) matching your application's needs.

For detailed telemetry specifications, see [`schemas/otelc-contrib/README.md`](schemas/otelc-contrib/README.md).

---

## Usage

### 1. Declare Instrumentation in Your Application

In your application's root directory, create an `otel.instrumentation.go` file (using the standard `//go:build tools` constraint) with blank imports for the desired instrumentation modules:

```go
//go:build tools

package tools

import (
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/go.opentelemetry.io/otel/init"
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/client"
	_ "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/server"
)
```

> **Note**: For instrumentations with separate client and server subpackages (such as `net/http/otelchttp` and `google.golang.org/grpc/otelcgrpc`), import only the subpackage(s) required by your application.

Run `go mod tidy` to resolve dependencies:

```sh
go mod tidy
```

Alternatively, use `otelc pin` to automatically discover and add matching instrumentations based on your application's dependencies:

```sh
otelc pin
```

### 2. Build Your Application

Build using the `otelc` compiler wrapper:

```sh
otelc go build -o myapp .
```

`otelc` automatically detects the declared rules, intercepts package compilation, and weaves the hooks directly into the resulting binary.

---

## Documentation

- [Runtime Configuration](docs/configuration.md): Runtime environment variables for root span filtering, instrumentation selection, and GLS limits.
- [Adding a New Instrumentation Hook](docs/instrument-guide.md): Guide for developing, testing, and contributing new instrumentation modules.
- [Rule Specification Reference][upstream-rules]: Canonical specification for `otelc.yaml` rule syntax, selectors, and modifiers in the upstream `otelc` repository.
- [Troubleshooting Guide](docs/troubleshooting.md): Common runtime issues, package initialization order (`runtime.Ready()`), and runtime selection gates.
- [GenAI Compatibility Matrix](docs/genai-compatibility-matrix.md): Supported features, token accounting, streaming, and semantic convention alignments for GenAI SDKs.
- [Semantic Conventions & Schema Registry](docs/semantic-conventions.md): Weaver schema registry workflow, code generation (`make generate`), and validation (`make lint-schema`).
- [Testing Strategy](docs/testing.md): Unit tests, integration tests against live apps, E2E tests, and upstream compatibility matrices (`latestlibbuild`, `latestlibrun`, `versionmatrix`).

[upstream-rules]: https://github.com/open-telemetry/opentelemetry-go-compile-instrumentation/blob/main/docs/rules.md

---

## Community

### Get Help

- [GitHub Discussions](https://github.com/open-telemetry/opentelemetry-go-compile-contrib/discussions) - Ask questions
- [GitHub Issues](https://github.com/open-telemetry/opentelemetry-go-compile-contrib/issues) - Report bugs
- [Slack Channel](https://cloud-native.slack.com/archives/C088D8GSSSF) - Real-time chat
- [Calendar](https://github.com/open-telemetry/community/#sig-go-compile-instrumentation) - Community meetings (Thursdays, UTC: 09:30 – 10:30)

## Contributing

We welcome contributions! See our [contributing guide](CONTRIBUTING.md) and [development docs](./docs/).

This project follows the [OpenTelemetry Code of Conduct](https://github.com/open-telemetry/community/blob/main/code-of-conduct.md).
Please also review our [AI usage policy](docs/AI_POLICY.md) if you use AI tools in your workflow.

Here is a list of community roles with current and previous members:

### Maintainers

- [Azhar Momin](https://github.com/amazingakai), Independent
- [Dario Castañe](https://github.com/darccio), Datadog
- [Haibin Zhang](https://github.com/NameHaibinZhang), Alibaba
- [Huxing Zhang](https://github.com/ralf0131), Alibaba
- [Kemal Akkoyun](https://github.com/kakkoyun), Datadog
- [Przemyslaw Delewski](https://github.com/pdelewski), Quesma
- [Xabier Martinez](https://github.com/txabman42), Cabify
- [Yi Yang](https://github.com/y1yang0), Alibaba

For more information about the maintainer role, see the [community repository](https://github.com/open-telemetry/community/blob/main/guides/contributor/membership.md#maintainer).

### Approvers

For more information about the approver role, see the [community repository](https://github.com/open-telemetry/community/blob/main/guides/contributor/membership.md#approver).

### Thanks to all of our contributors!

<a href="https://github.com/open-telemetry/opentelemetry-go-compile-contrib/graphs/contributors">
  <img alt="Repo contributors" src="https://contrib.rocks/image?repo=open-telemetry/opentelemetry-go-compile-contrib" />
</a>
