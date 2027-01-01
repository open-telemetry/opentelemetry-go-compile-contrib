# IBM/sarama instrumentation

Compile-time OpenTelemetry instrumentation for
[`github.com/IBM/sarama`](https://github.com/IBM/sarama), the Kafka client
formerly known as Shopify/sarama.

`NewClient` is the construction path shared by `NewSyncProducer`,
`NewAsyncProducer` and `NewConsumer`. Hooking it hands the client a private
copy of the `*sarama.Config` with a producer and a consumer interceptor
appended, so every producer and consumer built on that client is traced. The
interceptors record the client's broker and what its Kafka version supports, so
the caller's config is never modified: a config copied from another client's
(`client.Config()`) gets interceptors of its own. `NewConsumerGroup` and
`NewConsumerGroupFromClient` are hooked separately so each consumer group gets
its own interceptor carrying `messaging.consumer.group.name`, even when several
groups share one `*Config` or one `Client`.

## Spans

| Span            | Kind     | Starts                                     | Ends                                                       |
| --------------- | -------- | ------------------------------------------ | ---------------------------------------------------------- |
| `{topic} send`    | PRODUCER | first dispatch of the message (`OnSend`)    | broker result: `returnSuccesses`, `returnErrors` or `returnError` |
| `{topic} receive` | CONSUMER | delivery to the `Messages` channel (`OnConsume`) | immediately                                             |

Both carry `messaging.system=kafka`, `messaging.operation.name`,
`messaging.operation.type`, `messaging.destination.name`, `server.address`,
`server.port` (first configured broker) and, when present,
`messaging.kafka.message.key` and `messaging.message.body.size`. A receive span
also carries `messaging.destination.partition.id`, `messaging.kafka.offset`
and, for consumer groups, `messaging.consumer.group.name`.

### Producer

- The span stays open until the broker result, so its duration is the broker
  round trip. A failed send records the error, sets the status to `Error` and
  sets `error.type` to the Go error type, for example
  `github.com/IBM/sarama.KError`; `SendMessage` errors and partial
  `SendMessages` failures are visible.
- A successful send also carries the partition the record went to
  (`messaging.destination.partition.id`) and its offset
  (`messaging.kafka.offset`), so it can be matched to the record a consumer
  reads. The offset is left out when `Producer.RequiredAcks` is `NoResponse` or
  `Producer.Idempotent` is set, because sarama does not always report it then.
- sarama runs the producer interceptors again on every retry and on its internal
  `fin` control messages. `first_dispatch.go`, added to package sarama at
  compile time, reports whether a dispatch is the first
  (`msg.retries == 0 && msg.flags == 0`); only the first starts a span and
  injects the trace context.
- The W3C trace context is injected into the record headers. Injection is
  skipped when `Config.Version` is below `V0_11_0_0`, because those protocol
  versions cannot carry headers and sarama rejects messages that have them. The
  span is still recorded.

The parent of a producer span is, in order:

1. the span in a `context.Context` stored in `ProducerMessage.Metadata`;
2. for `SyncProducer.SendMessage` and `SendMessages`, the span active on the
   calling goroutine;
3. none: the span starts a new trace.

`OnSend` runs on sarama's dispatcher goroutine. The parent is never taken from
that goroutine's state, which would make concurrent in-flight sends children of
each other. An `AsyncProducer` has no call on the application's goroutine that
sees the message, so put a context in `Metadata` to parent its sends.

### Consumer

The receive span is created and ended in `OnConsume`, when a fetched message is
delivered to the `Messages` channel. It does not cover the application's
handler. Its parent is the trace context extracted from the record headers; a
message without one starts a new trace.

When the application is slower than `Consumer.MaxProcessingTime`, sarama runs
the interceptors again on the message it was waiting to deliver. That message
gets one receive span.

## Coupling to sarama internals

The result hooks target unexported methods of the unexported `*asyncProducer`
and `*syncProducer`, and `first_dispatch.go` reads the unexported
`ProducerMessage.retries` and `flags` fields. A sarama release that renames
any of them breaks the build of an instrumented application.

## Supported versions

`github.com/IBM/sarama` v1.61.1 is tested. Older releases are not.

## Enable / disable

```bash
export OTEL_GO_ENABLED_INSTRUMENTATIONS=sarama   # allow-list mode
export OTEL_GO_DISABLED_INSTRUMENTATIONS=sarama  # turn off only this library
```

Instrumentation key: `SARAMA` (case-insensitive).
