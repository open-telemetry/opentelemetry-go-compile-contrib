// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

const (
	lambdaFunctionName    = "test-function"
	lambdaFunctionVersion = "7"
	// lambdaInvokedARN is qualified with an alias, which cloud.resource_id
	// replaces with the version.
	lambdaInvokedARN  = "arn:aws:lambda:us-east-1:123456789012:function:test-function:live"
	lambdaResourceID  = "arn:aws:lambda:us-east-1:123456789012:function:test-function:7"
	lambdaAccountID   = "123456789012"
	lambdaXRayTraceID = "Root=1-5759e988-bd862e3fe1be46a994272793;Parent=53995c3f42cd8ad8;Sampled=1"

	lambdaRemoteTraceID  = "4bf92f3577b34da6a3ce929d0e0e4736"
	lambdaRemoteSpanID   = "00f067aa0ba902b7"
	lambdaRemoteParent   = "00-" + lambdaRemoteTraceID + "-" + lambdaRemoteSpanID + "-01"
	lambdaResultTimeout  = 15 * time.Second
	lambdaRuntimeAPIPath = "/2018-06-01/runtime/invocation/"
)

// lambdaInvoke is one event that lambdaRuntimeAPI hands to the function.
type lambdaInvoke struct {
	requestID string
	payload   string
	// traceID is the Lambda-Runtime-Trace-Id header, a full X-Ray trace header.
	traceID string
	// timeout is the time the invocation has from the moment the function
	// receives it, which sets the deadline. Zero means a minute.
	timeout time.Duration
}

// lambdaResult is what the function posted back for one invocation.
type lambdaResult struct {
	requestID string
	// failed is set when the function posted to the error endpoint.
	failed bool
	body   string
}

// lambdaRuntimeAPI is an in-process fake of the Lambda Runtime API that
// aws-lambda-go polls for events and posts results to.
type lambdaRuntimeAPI struct {
	t       *testing.T
	addr    string
	events  chan lambdaInvoke
	results chan lambdaResult
	done    chan struct{}
	// nextRequests receives a value for each request for the next event, as
	// long as it has room.
	nextRequests chan struct{}
}

func startLambdaRuntimeAPI(t *testing.T) *lambdaRuntimeAPI {
	t.Helper()

	api := &lambdaRuntimeAPI{
		t:            t,
		events:       make(chan lambdaInvoke, 8),
		results:      make(chan lambdaResult, 8),
		done:         make(chan struct{}),
		nextRequests: make(chan struct{}, 8),
	}
	server := httptest.NewServer(http.HandlerFunc(api.serve))
	api.addr = server.Listener.Addr().String()
	t.Cleanup(func() {
		// Release the request for the next event, which stays open as long as
		// the function is idle.
		close(api.done)
		server.CloseClientConnections()
		server.Close()
	})
	return api
}

func (a *lambdaRuntimeAPI) serve(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.Path, lambdaRuntimeAPIPath)
	if !ok {
		http.NotFound(w, r)
		return
	}

	if path == "next" {
		select {
		case a.nextRequests <- struct{}{}:
		default:
		}
		select {
		case event := <-a.events:
			timeout := event.timeout
			if timeout == 0 {
				timeout = time.Minute
			}
			deadline := time.Now().Add(timeout).UnixMilli()
			w.Header().Set("Lambda-Runtime-Aws-Request-Id", event.requestID)
			w.Header().Set("Lambda-Runtime-Deadline-Ms", strconv.FormatInt(deadline, 10))
			w.Header().Set("Lambda-Runtime-Invoked-Function-Arn", lambdaInvokedARN)
			if event.traceID != "" {
				w.Header().Set("Lambda-Runtime-Trace-Id", event.traceID)
			}
			_, _ = io.WriteString(w, event.payload)
		case <-a.done:
		case <-r.Context().Done():
		}
		return
	}

	requestID, kind, _ := strings.Cut(path, "/")
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	a.results <- lambdaResult{requestID: requestID, failed: kind == "error", body: string(body)}
}

// invoke sends one event to the function and waits for its result.
func (a *lambdaRuntimeAPI) invoke(event lambdaInvoke) lambdaResult {
	a.t.Helper()
	a.events <- event
	select {
	case result := <-a.results:
		require.Equal(a.t, event.requestID, result.requestID)
		return result
	case <-time.After(lambdaResultTimeout):
		a.t.Fatalf("function did not answer invocation %s", event.requestID)
		return lambdaResult{}
	}
}

// waitForNextRequests waits until the function has requested the next event n
// times since it started. aws-lambda-go requests the next event only after the
// flush that follows an invocation, so the second request means that the flush
// after the first invocation is over.
func (a *lambdaRuntimeAPI) waitForNextRequests(n int) {
	a.t.Helper()
	for i := range n {
		select {
		case <-a.nextRequests:
		case <-time.After(lambdaResultTimeout):
			a.t.Fatalf("function requested the next event %d times, want %d", i, n)
		}
	}
}

// newLambdaFixture returns a fixture that pins the settings the subtests rely
// on. The fixture passes os.Environ() to the function, so without the pins a
// variable set in the shell that runs the tests could change the outcome.
// Subtests override them after this call.
func newLambdaFixture(t *testing.T) *testutil.TestFixture {
	t.Helper()
	f := testutil.NewTestFixture(t)
	for _, env := range [][2]string{
		{"_LAMBDA_SERVER_PORT", ""},
		{"AWS_LAMBDA_INITIALIZATION_TYPE", "on-demand"},
		{"OTEL_SDK_DISABLED", "false"},
		{"OTEL_GO_ENABLED_INSTRUMENTATIONS", ""},
		{"OTEL_GO_DISABLED_INSTRUMENTATIONS", ""},
		{"OTEL_PROPAGATORS", "tracecontext,baggage"},
		{"OTEL_TRACES_SAMPLER", "parentbased_always_on"},
		{"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf"},
		{"OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "none"},
		{"OTEL_RESOURCE_ATTRIBUTES", ""},
		{"OTELC_DROP_ROOT_CLIENT_PRODUCER", ""},
		{"OTELC_EXCLUDED_SERVER_PATHS", ""},
	} {
		f.SetEnv(env[0], env[1])
	}
	return f
}

// startLambdaFunction starts the function with the environment that Lambda
// sets in an execution environment.
func startLambdaFunction(f *testutil.TestFixture, api *lambdaRuntimeAPI) {
	f.SetEnv("AWS_LAMBDA_RUNTIME_API", api.addr)
	f.SetEnv("AWS_LAMBDA_FUNCTION_NAME", lambdaFunctionName)
	f.SetEnv("AWS_LAMBDA_FUNCTION_VERSION", lambdaFunctionVersion)
	f.SetEnv("AWS_LAMBDA_FUNCTION_MEMORY_SIZE", "128")
	f.SetEnv("AWS_LAMBDA_LOG_STREAM_NAME", "2026/11/19/[7]0123456789abcdef")
	f.SetEnv("AWS_REGION", "us-east-1")
	f.Start("lambdafunction")
}

func lambdaServerSpan(t *testing.T, f *testutil.TestFixture, requestID string) ptrace.Span {
	t.Helper()
	return testutil.RequireSpan(t, f.Traces(),
		testutil.IsServer,
		testutil.HasAttribute("faas.invocation_id", requestID),
	)
}

func requireLambdaInvocationAttrs(t *testing.T, span ptrace.Span, trigger string) {
	t.Helper()
	testutil.RequireAttribute(t, span, "faas.trigger", trigger)
	testutil.RequireAttribute(t, span, "aws.lambda.invoked_arn", lambdaInvokedARN)
	testutil.RequireAttribute(t, span, "cloud.resource_id", lambdaResourceID)
	testutil.RequireAttribute(t, span, "cloud.account.id", lambdaAccountID)
}

func requireLambdaRemoteParent(t *testing.T, span ptrace.Span, traceID, spanID string) {
	t.Helper()
	require.Equal(t, traceID, span.TraceID().String())
	require.Equal(t, spanID, span.ParentSpanID().String())
}

func TestLambdaFunction(t *testing.T) {
	t.Parallel()
	testutil.Build(t, "", "lambdafunction", "go", "build", "-a")

	t.Run("invocation", func(t *testing.T) {
		f := newLambdaFixture(t)
		// Use the batch processor with a delay that outlasts the test, so a
		// span can only reach the collector through the flush that follows
		// each invocation.
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")
		f.SetEnv("OTEL_BSP_SCHEDULE_DELAY", "600000")

		downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(downstream.Close)
		f.SetEnv("DOWNSTREAM_URL", downstream.URL)

		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		// The X-Ray trace header is not a parent unless a propagator that
		// reads it is configured.
		first := api.invoke(lambdaInvoke{requestID: "request-1", payload: `{}`, traceID: lambdaXRayTraceID})
		require.False(t, first.failed, first.body)
		f.WaitForSpans(2)

		server := lambdaServerSpan(t, f, "request-1")
		require.Equal(t, lambdaFunctionName, server.Name())
		require.True(t, server.ParentSpanID().IsEmpty(), "invocation span must be a root span")
		require.Equal(t, ptrace.StatusCodeUnset, server.Status().Code())
		requireLambdaInvocationAttrs(t, server, "other")
		testutil.RequireAttribute(t, server, "faas.coldstart", true)

		client := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, server.TraceID(), client.TraceID())
		require.Equal(t, server.SpanID(), client.ParentSpanID())

		second := api.invoke(lambdaInvoke{requestID: "request-2", payload: `{}`})
		require.False(t, second.failed, second.body)
		f.WaitForSpans(4)
		testutil.RequireAttribute(t, lambdaServerSpan(t, f, "request-2"), "faas.coldstart", false)

		// Two invocations with one outbound call each; a Runtime API span would be a fifth.
		spans := testutil.AllSpans(f.Traces())
		require.Len(t, spans, 4)
		for _, span := range spans {
			if testutil.IsClient(span) {
				testutil.RequireAttribute(t, span, "http.response.status_code", int64(http.StatusNoContent))
			}
		}

		resource := f.Traces().ResourceSpans().At(0).Resource().Attributes().AsRaw()
		require.Equal(t, "aws", resource["cloud.provider"])
		require.Equal(t, "us-east-1", resource["cloud.region"])
		require.Equal(t, lambdaFunctionName, resource["faas.name"])
		require.Equal(t, lambdaFunctionVersion, resource["faas.version"])
		require.Equal(t, "test-service", resource["service.name"])
	})

	t.Run("flush skipped without time left before the deadline", func(t *testing.T) {
		f := newLambdaFixture(t)
		// As in the invocation test, only a flush can deliver a span.
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")
		f.SetEnv("OTEL_BSP_SCHEDULE_DELAY", "600000")
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		// 100 ms is inside the margin that the flush leaves before the
		// deadline, so a flush could make the invocation time out.
		late := api.invoke(lambdaInvoke{requestID: "request-late", payload: `{}`, timeout: 100 * time.Millisecond})
		require.False(t, late.failed, late.body)
		api.waitForNextRequests(2)
		require.Empty(t, testutil.AllSpans(f.Traces()), "the flush after a late invocation must be skipped")

		// The span stays buffered and goes out with the next flush.
		inTime := api.invoke(lambdaInvoke{requestID: "request-in-time", payload: `{}`})
		require.False(t, inTime.failed, inTime.body)
		f.WaitForSpans(2)
		lambdaServerSpan(t, f, "request-late")
		lambdaServerSpan(t, f, "request-in-time")
	})

	t.Run("API Gateway REST API event", func(t *testing.T) {
		f := newLambdaFixture(t)
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-rest", payload: `{
			"resource": "/items/{id}",
			"path": "/items/42",
			"httpMethod": "GET",
			"headers": {
				"Host": "abc123.execute-api.us-east-1.amazonaws.com",
				"User-Agent": "integration-test",
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Port": "443",
				"traceparent": "` + lambdaRemoteParent + `"
			},
			"queryStringParameters": {"verbose": "true"},
			"requestContext": {
				"resourcePath": "/items/{id}",
				"httpMethod": "GET",
				"protocol": "HTTP/1.1",
				"domainName": "abc123.execute-api.us-east-1.amazonaws.com",
				"identity": {"sourceIp": "203.0.113.7"}
			}
		}`})
		require.False(t, result.failed, result.body)
		// The hook reads the status code without consuming the response.
		require.JSONEq(t, `{"statusCode":200,"body":"ok"}`, result.body)
		f.WaitForSpans(1)

		span := f.RequireSingleSpan()
		require.Equal(t, "/items/{id}", span.Name())
		require.Equal(t, ptrace.SpanKindServer, span.Kind())
		requireLambdaRemoteParent(t, span, lambdaRemoteTraceID, lambdaRemoteSpanID)
		requireLambdaInvocationAttrs(t, span, "http")
		testutil.RequireAttribute(t, span, "http.route", "/items/{id}")
		testutil.RequireAttribute(t, span, "http.request.method", "GET")
		testutil.RequireAttribute(t, span, "http.response.status_code", int64(http.StatusOK))
		testutil.RequireAttribute(t, span, "url.path", "/items/42")
		testutil.RequireAttribute(t, span, "url.query", "verbose=true")
		testutil.RequireAttribute(t, span, "url.scheme", "https")
		testutil.RequireAttribute(t, span, "server.address", "abc123.execute-api.us-east-1.amazonaws.com")
		testutil.RequireAttribute(t, span, "server.port", int64(443))
		testutil.RequireAttribute(t, span, "client.address", "203.0.113.7")
		testutil.RequireAttribute(t, span, "user_agent.original", "integration-test")
		testutil.RequireAttribute(t, span, "network.protocol.version", "1.1")
	})

	t.Run("function URL with a streamed response", func(t *testing.T) {
		f := newLambdaFixture(t)
		f.SetEnv("STREAM_RESPONSE", "true")
		downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(downstream.Close)
		f.SetEnv("DOWNSTREAM_URL", downstream.URL)
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-stream", payload: `{
			"version": "2.0",
			"routeKey": "$default",
			"rawPath": "/stream",
			"rawQueryString": "",
			"headers": {"user-agent": "integration-test"},
			"requestContext": {
				"domainName": "abc123.lambda-url.us-east-1.on.aws",
				"http": {"method": "GET", "path": "/stream", "protocol": "HTTP/1.1", "sourceIp": "203.0.113.7"}
			}
		}`})
		require.False(t, result.failed, result.body)
		require.True(t, strings.HasSuffix(result.body, "streamed response"), result.body)
		f.WaitForSpans(2)

		server := lambdaServerSpan(t, f, "request-stream")
		require.Equal(t, ptrace.StatusCodeError, server.Status().Code())
		testutil.RequireAttribute(t, server, "http.response.status_code", int64(http.StatusBadGateway))
		testutil.RequireAttribute(t, server, "error.type", "502")

		// The downstream call happens while the response is streamed, after
		// the handler returned the stream.
		client := testutil.RequireSpan(t, f.Traces(), testutil.IsClient)
		require.Equal(t, server.SpanID(), client.ParentSpanID())
		require.LessOrEqual(t, client.EndTimestamp(), server.EndTimestamp(),
			"the child must not outlive the invocation span")
	})

	t.Run("API Gateway HTTP API event with a failing response", func(t *testing.T) {
		f := newLambdaFixture(t)
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-http", payload: `{
			"action": "server-error",
			"version": "2.0",
			"routeKey": "POST /orders/{id}",
			"rawPath": "/orders/9",
			"rawQueryString": "dry=1&sig=secret",
			"headers": {"user-agent": "integration-test"},
			"requestContext": {
				"domainName": "abc123.execute-api.us-east-1.amazonaws.com",
				"http": {"method": "POST", "path": "/orders/9", "protocol": "HTTP/1.1", "sourceIp": "203.0.113.7"}
			}
		}`})
		require.False(t, result.failed, result.body)
		f.WaitForSpans(1)

		span := f.RequireSingleSpan()
		require.Equal(t, "/orders/{id}", span.Name())
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		requireLambdaInvocationAttrs(t, span, "http")
		testutil.RequireAttribute(t, span, "http.route", "/orders/{id}")
		testutil.RequireAttribute(t, span, "http.request.method", "POST")
		testutil.RequireAttribute(t, span, "http.response.status_code", int64(http.StatusBadGateway))
		testutil.RequireAttribute(t, span, "error.type", "502")
		testutil.RequireAttribute(t, span, "url.query", "dry=1&sig=REDACTED")
	})

	t.Run("handler error", func(t *testing.T) {
		f := newLambdaFixture(t)
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-error", payload: `{"action":"error"}`})
		require.True(t, result.failed, result.body)
		f.WaitForSpans(1)

		span := f.RequireSingleSpan()
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, "handler failed", span.Status().Message())
		testutil.RequireAttribute(t, span, "error.type", "errorString")
		requireLambdaInvocationAttrs(t, span, "other")
	})

	t.Run("handler panic", func(t *testing.T) {
		f := newLambdaFixture(t)
		// As in the invocation test, only a flush can deliver the span. The
		// function exits after a panic, so this flush is the last chance.
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")
		f.SetEnv("OTEL_BSP_SCHEDULE_DELAY", "600000")
		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-panic", payload: `{"action":"panic"}`})
		require.True(t, result.failed, result.body)
		f.WaitForSpans(1)

		span := f.RequireSingleSpan()
		require.Equal(t, ptrace.StatusCodeError, span.Status().Code())
		require.Equal(t, "handler panicked", span.Status().Message())
		testutil.RequireAttribute(t, span, "error.type", "string")
	})

	// xray-lambda is not built in. An application can register its own
	// under that name; without one, autoprop drops the name.
	for _, registered := range []bool{false, true} {
		t.Run("X-Ray trace header with xray-lambda, application registration "+strconv.FormatBool(registered),
			func(t *testing.T) {
				f := newLambdaFixture(t)
				f.SetEnv("OTEL_PROPAGATORS", "tracecontext,baggage,xray-lambda")
				f.SetEnv("REGISTER_XRAY_LAMBDA", strconv.FormatBool(registered))

				xrayHeaders := make(chan string, 1)
				downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					xrayHeaders <- r.Header.Get("X-Amzn-Trace-Id")
					w.WriteHeader(http.StatusNoContent)
				}))
				t.Cleanup(downstream.Close)
				f.SetEnv("DOWNSTREAM_URL", downstream.URL)

				api := startLambdaRuntimeAPI(t)
				startLambdaFunction(f, api)

				// The event is not an HTTP event, so only a propagator that
				// reads the trace of the invocation itself can find a parent.
				result := api.invoke(lambdaInvoke{requestID: "request-xray", payload: `{}`, traceID: lambdaXRayTraceID})
				require.False(t, result.failed, result.body)
				f.WaitForSpans(2)

				span := lambdaServerSpan(t, f, "request-xray")
				if !registered {
					require.True(t, span.ParentSpanID().IsEmpty(), "invocation span must be a root span")
					require.Empty(t, <-xrayHeaders)
					return
				}
				requireLambdaRemoteParent(t, span, "5759e988bd862e3fe1be46a994272793", "53995c3f42cd8ad8")
				// The registered propagator also injects into outbound requests.
				require.Contains(t, <-xrayHeaders, "Root=1-5759e988-bd862e3fe1be46a994272793;")
			})
	}

	t.Run("instrumentation disabled", func(t *testing.T) {
		f := newLambdaFixture(t)
		f.SetEnv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "aws_lambda")
		// As in the invocation test, only the flush that follows the
		// invocation can deliver the span. It still runs when the
		// instrumentation is disabled.
		f.SetEnv("OTEL_GO_SIMPLE_SPAN_PROCESSOR", "false")
		f.SetEnv("OTEL_BSP_SCHEDULE_DELAY", "600000")

		downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(downstream.Close)
		f.SetEnv("DOWNSTREAM_URL", downstream.URL)

		api := startLambdaRuntimeAPI(t)
		startLambdaFunction(f, api)

		result := api.invoke(lambdaInvoke{requestID: "request-disabled", payload: `{}`})
		require.False(t, result.failed, result.body)
		f.WaitForSpans(1)

		// Only the downstream call is traced; otelchttp skips Runtime API requests.
		span := f.RequireSingleSpan()
		require.Equal(t, ptrace.SpanKindClient, span.Kind())
		require.True(t, span.ParentSpanID().IsEmpty())

		resource := f.Traces().ResourceSpans().At(0).Resource().Attributes().AsRaw()
		require.NotContains(t, resource, "faas.name")
	})
}
