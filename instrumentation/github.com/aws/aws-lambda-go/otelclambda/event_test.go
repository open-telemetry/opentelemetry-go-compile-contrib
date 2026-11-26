// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
)

const (
	// restAPIEvent is an API Gateway REST API proxy event. HTTP APIs send the
	// same shape with payload format 1.0.
	restAPIEvent = `{
		"resource": "/pets/{id}",
		"path": "/pets/7",
		"httpMethod": "GET",
		"headers": {
			"Host": "abc123.execute-api.eu-west-1.amazonaws.com",
			"User-Agent": "curl/8.7.1",
			"X-Forwarded-For": "203.0.113.7, 130.176.1.1",
			"X-Forwarded-Port": "443",
			"X-Forwarded-Proto": "https"
		},
		"multiValueHeaders": {
			"Accept": ["text/html", "application/json"]
		},
		"queryStringParameters": {"tag": "b"},
		"multiValueQueryStringParameters": {"tag": ["a", "b"], "q": ["cats & dogs"], "sig": ["secret"]},
		"requestContext": {
			"resourcePath": "/pets/{id}",
			"httpMethod": "GET",
			"protocol": "HTTP/1.1",
			"stage": "prod",
			"domainName": "abc123.execute-api.eu-west-1.amazonaws.com",
			"identity": {"sourceIp": "203.0.113.7"}
		},
		"body": null,
		"isBase64Encoded": false
	}`

	// httpAPIEvent is an API Gateway HTTP API event with payload format 2.0.
	httpAPIEvent = `{
		"version": "2.0",
		"routeKey": "POST /orders/{id}",
		"rawPath": "/prod/orders/9",
		"rawQueryString": "dry=1&X-Amz-Signature=abc",
		"headers": {
			"host": "abc123.execute-api.eu-west-1.amazonaws.com",
			"user-agent": "curl/8.7.1",
			"x-forwarded-proto": "https",
			"x-forwarded-port": "443"
		},
		"requestContext": {
			"domainName": "abc123.execute-api.eu-west-1.amazonaws.com",
			"http": {
				"method": "POST",
				"path": "/prod/orders/9",
				"protocol": "HTTP/1.1",
				"sourceIp": "203.0.113.7",
				"userAgent": "curl/8.7.1"
			},
			"routeKey": "POST /orders/{id}",
			"stage": "prod"
		},
		"isBase64Encoded": false
	}`

	// functionURLEvent has the 2.0 shape with the default route key.
	functionURLEvent = `{
		"version": "2.0",
		"routeKey": "$default",
		"rawPath": "/hello",
		"rawQueryString": "",
		"headers": {"host": "abcdefg.lambda-url.eu-west-1.on.aws", "x-forwarded-proto": "https"},
		"requestContext": {
			"domainName": "abcdefg.lambda-url.eu-west-1.on.aws",
			"http": {"method": "PURGE", "path": "/hello", "protocol": "HTTP/1.1", "sourceIp": "203.0.113.7"},
			"routeKey": "$default"
		}
	}`

	// albEvent is an Application Load Balancer event with multi-value headers
	// turned off.
	albEvent = `{
		"requestContext": {
			"elb": {"targetGroupArn": "arn:aws:elasticloadbalancing:eu-west-1:123456789012:targetgroup/fn/6d0ecf831eec9f09"}
		},
		"httpMethod": "GET",
		"path": "/lambda",
		"queryStringParameters": {"q": "cats%20%26%20dogs", "Signature": "abc"},
		"headers": {
			"host": "lambda-alb-123578498.eu-west-1.elb.amazonaws.com:8080",
			"user-agent": "curl/8.7.1",
			"x-forwarded-for": "198.51.100.4, 10.0.0.1",
			"x-forwarded-port": "8080",
			"x-forwarded-proto": "http"
		},
		"body": "",
		"isBase64Encoded": false
	}`

	// albMultiValueEvent is an Application Load Balancer event with
	// multi-value headers turned on.
	albMultiValueEvent = `{
		"requestContext": {"elb": {"targetGroupArn": "arn"}},
		"httpMethod": "POST",
		"path": "/lambda",
		"multiValueQueryStringParameters": {"id": ["1", "2"]},
		"multiValueHeaders": {
			"host": ["lambda-alb-123578498.eu-west-1.elb.amazonaws.com"],
			"traceparent": ["` + testTraceparent + `"],
			"x-forwarded-proto": ["https"]
		}
	}`
)

func stringAttrs(attrs []attribute.KeyValue) map[string]any {
	m := make(map[string]any, len(attrs))
	for _, attr := range attrs {
		m[string(attr.Key)] = attr.Value.AsInterface()
	}
	return m
}

func TestParseHTTPEvent(t *testing.T) {
	tests := []struct {
		name      string
		payload   string
		wantRoute string
		wantAttrs map[string]any
	}{
		{
			name:      "API Gateway REST API",
			payload:   restAPIEvent,
			wantRoute: "/pets/{id}",
			wantAttrs: map[string]any{
				"http.request.method":      "GET",
				"http.route":               "/pets/{id}",
				"url.path":                 "/pets/7",
				"url.query":                "q=cats+%26+dogs&sig=REDACTED&tag=a&tag=b",
				"url.scheme":               "https",
				"server.address":           "abc123.execute-api.eu-west-1.amazonaws.com",
				"server.port":              int64(443),
				"client.address":           "203.0.113.7",
				"user_agent.original":      "curl/8.7.1",
				"network.protocol.version": "1.1",
			},
		},
		{
			name:      "API Gateway HTTP API",
			payload:   httpAPIEvent,
			wantRoute: "/orders/{id}",
			wantAttrs: map[string]any{
				"http.request.method":      "POST",
				"http.route":               "/orders/{id}",
				"url.path":                 "/prod/orders/9",
				"url.query":                "dry=1&X-Amz-Signature=REDACTED",
				"url.scheme":               "https",
				"server.address":           "abc123.execute-api.eu-west-1.amazonaws.com",
				"server.port":              int64(443),
				"client.address":           "203.0.113.7",
				"user_agent.original":      "curl/8.7.1",
				"network.protocol.version": "1.1",
			},
		},
		{
			name:    "function URL",
			payload: functionURLEvent,
			wantAttrs: map[string]any{
				// PURGE is not a method the semantic conventions know.
				"http.request.method":          "_OTHER",
				"http.request.method_original": "PURGE",
				"url.path":                     "/hello",
				"url.scheme":                   "https",
				"server.address":               "abcdefg.lambda-url.eu-west-1.on.aws",
				"client.address":               "203.0.113.7",
				"network.protocol.version":     "1.1",
			},
		},
		{
			name:    "Application Load Balancer",
			payload: albEvent,
			wantAttrs: map[string]any{
				"http.request.method": "GET",
				"url.path":            "/lambda",
				"url.query":           "Signature=REDACTED&q=cats%20%26%20dogs",
				"url.scheme":          "http",
				"server.address":      "lambda-alb-123578498.eu-west-1.elb.amazonaws.com",
				"server.port":         int64(8080),
				"client.address":      "198.51.100.4",
				"user_agent.original": "curl/8.7.1",
			},
		},
		{
			name:    "Application Load Balancer with multi-value headers",
			payload: albMultiValueEvent,
			wantAttrs: map[string]any{
				"http.request.method": "POST",
				"url.path":            "/lambda",
				"url.query":           "id=1&id=2",
				"url.scheme":          "https",
				"server.address":      "lambda-alb-123578498.eu-west-1.elb.amazonaws.com",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseEvent([]byte(tt.payload))

			require.True(t, got.isHTTP)
			assert.Equal(t, "http", got.trigger().Value.AsString())
			assert.Equal(t, tt.wantRoute, got.route)
			assert.Equal(t, tt.wantAttrs, stringAttrs(got.attrs))
		})
	}
}

func TestParseEventHeaders(t *testing.T) {
	t.Run("names are canonicalized", func(t *testing.T) {
		got := parseEvent([]byte(httpAPIEvent))
		assert.Equal(t, "curl/8.7.1", got.headers.Get("User-Agent"))
	})

	t.Run("multi-value headers keep every value", func(t *testing.T) {
		got := parseEvent([]byte(restAPIEvent))
		assert.Equal(t, []string{"text/html", "application/json"}, got.headers.Values("Accept"))
		assert.Equal(t, "curl/8.7.1", got.headers.Get("User-Agent"))
	})

	t.Run("multi-value headers alone", func(t *testing.T) {
		got := parseEvent([]byte(albMultiValueEvent))
		assert.Equal(t, testTraceparent, got.headers.Get("Traceparent"))
	})
}

func TestParseNonHTTPEvent(t *testing.T) {
	payloads := map[string]string{
		"empty":            ``,
		"null":             `null`,
		"string":           `"requestContext"`,
		"array":            `[{"requestContext":{}}]`,
		"invalid JSON":     `{"requestContext":`,
		"SQS":              `{"Records":[{"eventSource":"aws:sqs","body":"{}"}]}`,
		"EventBridge":      `{"version":"0","detail-type":"Scheduled Event","source":"aws.events","detail":{}}`,
		"custom":           `{"httpMethod":"GET","resource":"/pets","path":"/pets"}`,
		"WebSocket API":    `{"requestContext":{"routeKey":"$connect","eventType":"CONNECT","connectionId":"a"}}`,
		"null context":     `{"httpMethod":"GET","resource":"/pets","requestContext":null}`,
		"2.0 without http": `{"version":"2.0","routeKey":"GET /pets","requestContext":{"domainName":"a"}}`,
		// A field of an unexpected type fails the decoding as a whole.
		"wrong field type": `{"httpMethod":"GET","resource":"/pets","headers":["a"],"requestContext":{}}`,
		// Lambda authorizers get the request they decide on, not the request
		// itself, so they are not HTTP server invocations.
		"REST API REQUEST authorizer": `{"type":"REQUEST",` +
			`"methodArn":"arn:aws:execute-api:eu-west-1:123456789012:abc123/prod/GET/pets/7",` +
			`"resource":"/pets/{id}","path":"/pets/7","httpMethod":"GET",` +
			`"headers":{"traceparent":"` + testTraceparent + `"},` +
			`"requestContext":{"resourcePath":"/pets/{id}","httpMethod":"GET","identity":{"sourceIp":"203.0.113.7"}}}`,
		"HTTP API REQUEST authorizer, payload format 1.0": `{"version":"1.0","type":"REQUEST",` +
			`"methodArn":"arn:aws:execute-api:eu-west-1:123456789012:abc123/$default/GET/pets",` +
			`"resource":"/pets","path":"/pets","httpMethod":"GET","headers":{},"requestContext":{}}`,
		"HTTP API REQUEST authorizer, payload format 2.0": `{"version":"2.0","type":"REQUEST",` +
			`"routeArn":"arn:aws:execute-api:eu-west-1:123456789012:abc123/$default/POST/orders",` +
			`"identitySource":["token"],"routeKey":"POST /orders","rawPath":"/orders","rawQueryString":"",` +
			`"headers":{"traceparent":"` + testTraceparent + `"},` +
			`"requestContext":{"domainName":"abc123.execute-api.eu-west-1.amazonaws.com",` +
			`"http":{"method":"POST","path":"/orders","protocol":"HTTP/1.1","sourceIp":"203.0.113.7"}}}`,
	}
	for name, payload := range payloads {
		t.Run(name, func(t *testing.T) {
			got := parseEvent([]byte(payload))

			assert.False(t, got.isHTTP)
			assert.Equal(t, "other", got.trigger().Value.AsString())
			assert.Empty(t, got.route)
			assert.Empty(t, got.headers)
			assert.Empty(t, got.attrs)
		})
	}
}

func TestHTTPAttrsScheme(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		want    any
	}{
		{
			name:    "API Gateway defaults to https",
			payload: `{"resource":"/","httpMethod":"GET","requestContext":{}}`,
			want:    "https",
		},
		{
			name: "unknown forwarded protocol is ignored",
			payload: `{"resource":"/","httpMethod":"GET","headers":{"X-Forwarded-Proto":"ws"},
				"requestContext":{}}`,
			want: "https",
		},
		{
			name:    "load balancer has no default",
			payload: `{"httpMethod":"GET","path":"/","requestContext":{"elb":{}}}`,
			want:    nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attrs := stringAttrs(parseEvent([]byte(tt.payload)).attrs)
			assert.Equal(t, tt.want, attrs["url.scheme"])
		})
	}
}

func TestHTTPAttrsMethod(t *testing.T) {
	tests := []struct {
		method string
		want   map[string]any
	}{
		{method: "DELETE", want: map[string]any{"http.request.method": "DELETE"}},
		{
			method: "delete",
			want:   map[string]any{"http.request.method": "DELETE", "http.request.method_original": "delete"},
		},
		{
			method: "PURGE",
			want:   map[string]any{"http.request.method": "_OTHER", "http.request.method_original": "PURGE"},
		},
		{method: "", want: map[string]any{"http.request.method": "_OTHER"}},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			assert.Equal(t, tt.want, stringAttrs(httpAttrs(httpRequest{method: tt.method})))
		})
	}
}

func TestHTTPAttrsServerPort(t *testing.T) {
	// A port without an address says nothing, and a port that is not a
	// number is dropped.
	for _, payload := range []string{
		`{"httpMethod":"GET","headers":{"x-forwarded-port":"443"},"requestContext":{"elb":{}}}`,
		`{"httpMethod":"GET","headers":{"host":"example.com","x-forwarded-port":"https"},"requestContext":{"elb":{}}}`,
	} {
		assert.NotContains(t, stringAttrs(parseEvent([]byte(payload)).attrs), "server.port", payload)
	}
}

func TestEncodeQuery(t *testing.T) {
	assert.Empty(t, encodeQuery(nil, nil, true))
	assert.Equal(t, "a=1&b=x+y", encodeQuery(map[string]string{"b": "x y", "a": "1"}, nil, true))
	assert.Equal(t, "a=1&b=x y", encodeQuery(map[string]string{"b": "x y", "a": "1"}, nil, false))
	assert.Equal(t, "a=1&a=2", encodeQuery(map[string]string{"a": "2"}, map[string][]string{"a": {"1", "2"}}, true))
	assert.Equal(t, "AWSAccessKeyId=REDACTED", encodeQuery(map[string]string{"AWSAccessKeyId": "AKIA"}, nil, false))
	// An ALB passes keys encoded, so an encoded sensitive key is matched decoded.
	assert.Equal(t, "%73ig=REDACTED&X%2DAmz%2DSignature=REDACTED",
		encodeQuery(map[string]string{"%73ig": "secret", "X%2DAmz%2DSignature": "secret"}, nil, false))
	// API Gateway passes keys decoded, so they are not decoded again.
	assert.Equal(t, "%2573ig=public", encodeQuery(map[string]string{"%73ig": "public"}, nil, true))
}

// FuzzParseEvent checks that no payload makes the hook panic. The payload
// comes from whoever invokes the function, and a panic in the hook would be
// reported as a panic of the handler.
func FuzzParseEvent(f *testing.F) {
	for _, seed := range []string{
		restAPIEvent, httpAPIEvent, functionURLEvent, albEvent, albMultiValueEvent,
		``, `null`, `{}`, `{"requestContext":null}`, `{"requestContext":{"http":null,"elb":null}}`,
		`{"version":"2.0","routeKey":"","requestContext":{"http":{}}}`,
		`{"version":"2.0","routeKey":"GET","requestContext":{"http":{"protocol":"HTTP/"}}}`,
		`{"requestContext":{"elb":{}},"headers":{"":""},"multiValueHeaders":{"a":[]}}`,
		`{"resource":"/","httpMethod":"GET","requestContext":{},"multiValueQueryStringParameters":{"a":null}}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, payload []byte) {
		got := parseEvent(payload)
		if !got.isHTTP {
			assert.Empty(t, got.attrs)
			assert.Empty(t, got.route)
			return
		}
		assert.Contains(t, stringAttrs(got.attrs), "http.request.method")
	})
}
