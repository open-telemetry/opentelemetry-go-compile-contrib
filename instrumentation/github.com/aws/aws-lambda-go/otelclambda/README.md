# aws/aws-lambda-go instrumentation

Compile-time OpenTelemetry instrumentation for
[`github.com/aws/aws-lambda-go`](https://github.com/aws/aws-lambda-go).

It creates one `SERVER` span per invocation, makes it the parent of everything the handler
does, and flushes telemetry before Lambda can freeze the execution environment.

| Target | Hook | Notes |
| --- | --- | --- |
| `lambda.callBytesHandlerFunc` | before, after | Starts and ends the invocation span. Every `lambda.Start*` entry point reaches this function once per invocation. It recovers a panic of the handler itself and returns it as an error, so a panic ends the span the same way a returned error does. A response that is still being produced, such as a stream, is wrapped so that the span ends when it has been sent, see [Streamed responses](#streamed-responses). |
| `lambda.handleInvoke` | after | Flushes telemetry within the deadline of the invocation, see [Flush](#flush). The function returns after the response or the error is posted to the Runtime API and before the next event is requested, also when the handler panicked. |

Both targets are unexported functions.

## Invocation span

The span is named after the function (`AWS_LAMBDA_FUNCTION_NAME`). For an API Gateway event
with a route, the name is the route, for example `/pets/{id}`.

| Attribute | Value |
| --- | --- |
| `faas.trigger` | `http` for API Gateway (REST and HTTP), Application Load Balancer and function URL events, `other` for every other event, including the event of a Lambda authorizer. |
| `faas.invocation_id` | The AWS request ID. |
| `faas.coldstart` | `true` for the first invocation of an execution environment, unless it was initialized with provisioned concurrency. |
| `aws.lambda.invoked_arn` | The ARN the function was invoked with. |
| `cloud.resource_id` | The invoked ARN. An alias or other qualifier is replaced by the function version (`AWS_LAMBDA_FUNCTION_VERSION`), because an alias moves between versions. |
| `cloud.account.id` | The account ID in the invoked ARN. |
| `error.type` | Set when the invocation failed, see [Errors](#errors). |

The trigger is read from the shape of the payload. Mapping the remaining triggers to
`pubsub`, `datasource` and `timer` is a follow-up.

### HTTP events

A span for an HTTP event also carries HTTP server attributes. Each is set only when the
event holds its value. The event of a Lambda authorizer (with `methodArn` or `routeArn`) has
the shape of the request it decides on, but the authorizer does not serve that request, so
it is not an HTTP event and the headers in it are not a parent.

| Attribute | API Gateway REST API, HTTP API (1.0) | HTTP API (2.0), function URL | Application Load Balancer |
| --- | --- | --- | --- |
| `http.request.method` | `httpMethod` | `requestContext.http.method` | `httpMethod` |
| `http.route` | `resource` | `routeKey` without the method, not for `$default` | not set |
| `url.path` | `path` | `rawPath` | `path` |
| `url.query` | query parameters, encoded and ordered by key | `rawQueryString` | query parameters as received, ordered by key |
| `url.scheme` | `X-Forwarded-Proto`, else `https` | `X-Forwarded-Proto`, else `https` | `X-Forwarded-Proto` |
| `server.address` | `requestContext.domainName`, else `Host` | `requestContext.domainName`, else `Host` | `Host` |
| `server.port` | `X-Forwarded-Port` | `X-Forwarded-Port` | `X-Forwarded-Port` |
| `client.address` | `requestContext.identity.sourceIp` | `requestContext.http.sourceIp` | first address in `X-Forwarded-For` |
| `user_agent.original` | `User-Agent` | `User-Agent` | `User-Agent` |
| `network.protocol.version` | `requestContext.protocol` | `requestContext.http.protocol` | not set |

`http.request.method` follows the known methods of the
[net/http instrumentation](../../../../net/http/otelchttp/README.md#http-known-methods),
including `OTEL_INSTRUMENTATION_HTTP_KNOWN_METHODS`: a known method is set in upper case,
any other method is set as `_OTHER`, and `http.request.method_original` holds the method as
it was sent when that differs.

`http.response.status_code` is the `statusCode` of the response the handler returned, or
the `StatusCode` of a streamed `events.LambdaFunctionURLStreamingResponse`. A status code of
500 or above sets the span status to `Error` and `error.type` to the status code. Any other
`io.Reader` is not read, so its span has no status code.

### Streamed responses

When the handler returns an `io.Reader` that is still being produced, for example the
response of [`lambdaurl`](https://pkg.go.dev/github.com/aws/aws-lambda-go/lambdaurl) in
response streaming mode, the invocation is not over when the handler returns. The hook
replaces the response with a wrapper that ends the span when aws-lambda-go closes it after
posting it to the Runtime API, so the span covers the streaming and the spans the handler
creates while it streams. The wrapper keeps the `ContentType` method of the response, and
the response is still closed when it is an `io.Closer`.

In-memory responses (`*bytes.Buffer`, `*bytes.Reader`, `*strings.Reader` and other readers
with a `Bytes` method) are complete when the handler returns and are not wrapped.

The values of the query parameters that the URL semantic conventions list as sensitive
(`sig`, `Signature`, `AWSAccessKeyId`, `X-Amz-Signature`, `X-Amz-Credential`,
`X-Amz-Security-Token`, `X-Goog-Signature`) are replaced by `REDACTED`. A key that arrives
percent-encoded, as in an Application Load Balancer or HTTP API event, is matched in its
decoded form, so `%73ig` is redacted like `sig`.

### Parent

The parent of the span is extracted with the propagators selected by `OTEL_PROPAGATORS`,
from one of these sources:

1. The W3C fields (`traceparent`, `tracestate` and `baggage`) in the Lambda client context,
   when they hold a field that the propagators read a span context from. Baggage alone does
   not count.
2. Otherwise, the headers in the payload of an HTTP event. For any other event, the
   propagators are still called, with no headers.

The semantic conventions do not define these sources. The order prefers the context of the
direct caller over a context that travels inside the event. Only one source is read, so the
context of the caller and the context in the event are never mixed.

The client context fields are read through `LambdaContext.W3C()`, which is in
aws-lambda-go but not in a release yet
([aws/aws-lambda-go#646](https://github.com/aws/aws-lambda-go/pull/646)). The hook detects
the method at run time, so it starts working with the first release that has it.

#### X-Ray trace header of the invocation

The `xray-lambda` propagator of the semantic conventions, which takes the parent from the
X-Ray trace header that Lambda sets for the invocation, is not built in yet. autoprop does
not know the name and drops it. With `OTEL_PROPAGATORS=xray-lambda` alone, the default
`tracecontext,baggage` is used; in a list, the other propagators remain. The error is only
logged when `OTEL_LOG_LEVEL` enables it.

An application can register its own propagator under that name with
`autoprop.RegisterTextMapPropagator`. Because the propagators are called for every
invocation, such a propagator can supply the parent of events without headers, such as SQS.
It should read the header from the context it is given, where aws-lambda-go stores it under
the plain string key `x-amzn-trace-id`, and not from `_X_AMZN_TRACE_ID`: aws-lambda-go does
not set that variable when one execution environment serves concurrent invocations
(`AWS_LAMBDA_MAX_CONCURRENCY` above 1).

The plain `xray` propagator still reads the `X-Amzn-Trace-Id` header of HTTP events.

### Errors

When the handler returns an error or panics:

- the span status is `Error` with the error message,
- `error.type` is the error type that aws-lambda-go reports to Lambda, for example
  `errorString`,
- a log record with severity `ERROR` is emitted in the context of the span, with
  `exception.type`, `exception.message` and, for a panic, `exception.stacktrace`.

The error is not recorded as a span event.

## Resource

The instrumentation registers the resource detector of
[`go.opentelemetry.io/contrib/detectors/aws/lambda`](https://pkg.go.dev/go.opentelemetry.io/contrib/detectors/aws/lambda).
It adds `cloud.provider`, `cloud.region`, `faas.name`, `faas.version`, `faas.instance` and
`faas.max_memory`. `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_SERVICE_NAME` still win.

## Flush

Lambda freezes the execution environment between invocations, so telemetry that is still in
a batch processor would be exported with the next invocation, or lost. The hook calls
`runtime.ForceFlush` after every invocation. The flush runs after the response is posted, so
it does not delay the response. It does delay the next invocation of the environment and it
counts towards the billed duration.

The flush also counts towards the function timeout. Lambda ends an invocation only when the
runtime requests the next event, so a flush that runs past the deadline makes Lambda report
a timeout for an invocation that has already answered, and reset the execution environment:
the next invocation is a cold start, and the buffered telemetry is lost. The timeout of the
flush is therefore the smaller of:

- 5 seconds,
- the time left until the deadline of the invocation (`Lambda-Runtime-Deadline-Ms`), minus a
  margin of 200 milliseconds for the runtime to request the next event.

When no more than the margin is left, or the deadline has passed, the flush is skipped. The
telemetry stays buffered for the flush after the next invocation, and is lost if the
execution environment shuts down first. When the deadline is unknown, the flush gets 5
seconds. With `OTEL_LOG_LEVEL=debug`, both cases are logged.

When one execution environment serves concurrent invocations (`AWS_LAMBDA_MAX_CONCURRENCY`
above 1), each flush is capped by the deadline of its own invocation.

The flush also runs when this instrumentation is disabled, so the spans, metrics and logs of
the other instrumentations, such as the `net/http` client, are still delivered. With
`OTEL_SDK_DISABLED=true` there is nothing to flush and the hook returns at once.

Whenever a metrics exporter is configured, which is the default, every flush sends a metrics
export request, even when nothing was recorded. Set `OTEL_METRICS_EXPORTER=none` to avoid
it. `OTEL_GO_DISABLED_INSTRUMENTATIONS=runtimemetrics` only turns off the Go runtime metrics
themselves, not the request.

## No spans for the Runtime API

aws-lambda-go talks to the Lambda Runtime API over `net/http`. The `net/http` client
instrumentation skips those requests, so the polling for the next event and the posting of
a result do not show up as client spans.

## Limits

- Only the Runtime API mode is covered, which is what the `provided.al2023` and
  `provided.al2` runtimes use. The RPC mode of the retired `go1.x` runtime does not reach
  the hooked functions.
- The instrumentation is trace-only. FaaS metrics are a follow-up.

### Enable / disable

```bash
export OTEL_GO_ENABLED_INSTRUMENTATIONS=aws_lambda
export OTEL_GO_DISABLED_INSTRUMENTATIONS=aws_lambda
```

Instrumentation key: `AWS_LAMBDA` (case-insensitive). A disabled instrumentation creates no
span and registers no resource detector. It still flushes telemetry after every invocation,
see [Flush](#flush).

## Supported versions

- Module: `github.com/aws/aws-lambda-go`
- Minimum bound: **v1.37.0**.

## Tests

```bash
go test -C instrumentation/github.com/aws/aws-lambda-go/otelclambda ./...

# Integration (requires: make build)
go -C test test -tags=integration -run TestLambdaFunction ./integration/
```
