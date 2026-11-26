// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

const (
	payloadFormatV2 = "2.0"
	// defaultRouteKey is the catch-all route key of HTTP APIs and function URLs;
	// it names no route.
	defaultRouteKey = "$default"

	schemeHTTP  = "http"
	schemeHTTPS = "https"

	protocolHTTP = "http"

	minHTTPStatus         = 100
	maxHTTPStatus         = 599
	httpEventAttrCapacity = 10
)

// requestContextKey is a cheap pre-check: every HTTP event has it, so a
// payload without it is not decoded.
var requestContextKey = []byte(`"requestContext"`) //nolint:gochecknoglobals // constant byte pattern

// event is what the span needs from the payload of an invocation.
type event struct {
	isHTTP  bool
	route   string
	headers http.Header
	attrs   []attribute.KeyValue
}

func (e event) trigger() attribute.KeyValue {
	if e.isHTTP {
		return semconv.FaaSTriggerHTTP
	}
	return semconv.FaaSTriggerOther
}

// eventProbe holds the fields of the three HTTP event shapes: API Gateway
// REST/HTTP API 1.0; HTTP API 2.0 and function URLs; ALB target groups.
type eventProbe struct {
	Version                         string              `json:"version"`
	Resource                        string              `json:"resource"`
	RouteKey                        string              `json:"routeKey"`
	HTTPMethod                      string              `json:"httpMethod"`
	Path                            string              `json:"path"`
	RawPath                         string              `json:"rawPath"`
	RawQueryString                  string              `json:"rawQueryString"`
	Headers                         map[string]string   `json:"headers"`
	MultiValueHeaders               map[string][]string `json:"multiValueHeaders"`
	QueryStringParameters           map[string]string   `json:"queryStringParameters"`
	MultiValueQueryStringParameters map[string][]string `json:"multiValueQueryStringParameters"`
	// MethodARN and RouteARN are set only in the event of a Lambda
	// authorizer, which otherwise has the shape of the request it decides on.
	MethodARN      string `json:"methodArn"`
	RouteARN       string `json:"routeArn"`
	RequestContext *struct {
		DomainName string `json:"domainName"`
		Protocol   string `json:"protocol"`
		Identity   struct {
			SourceIP string `json:"sourceIp"`
		} `json:"identity"`
		HTTP *struct {
			Method   string `json:"method"`
			Protocol string `json:"protocol"`
			SourceIP string `json:"sourceIp"`
		} `json:"http"`
		ELB *struct {
			TargetGroupARN string `json:"targetGroupArn"`
		} `json:"elb"`
	} `json:"requestContext"`
}

// parseEvent reads the trigger of an invocation from the shape of its
// payload. A payload that is not one of the known HTTP events, or that does
// not decode, is reported as a non-HTTP event.
func parseEvent(payload []byte) event {
	if !bytes.Contains(payload, requestContextKey) {
		return event{}
	}
	var probe eventProbe
	if err := json.Unmarshal(payload, &probe); err != nil || probe.RequestContext == nil ||
		probe.MethodARN != "" || probe.RouteARN != "" {
		return event{}
	}

	rc := probe.RequestContext
	switch {
	case rc.ELB != nil:
		return probe.albEvent()
	case probe.Version == payloadFormatV2 && rc.HTTP != nil:
		return probe.apiGatewayV2Event()
	case probe.HTTPMethod != "" && probe.Resource != "":
		return probe.apiGatewayV1Event()
	default:
		return event{}
	}
}

// requestHeaders merges the single-value and multi-value headers of the
// payload. The names are canonicalized, because their case differs between
// the event sources.
func (p *eventProbe) requestHeaders() http.Header {
	headers := make(http.Header, len(p.Headers)+len(p.MultiValueHeaders))
	for name, value := range p.Headers {
		headers.Set(name, value)
	}
	for name, values := range p.MultiValueHeaders {
		if len(values) > 0 {
			headers[http.CanonicalHeaderKey(name)] = values
		}
	}
	return headers
}

func (p *eventProbe) apiGatewayV1Event() event {
	headers := p.requestHeaders()
	rc := p.RequestContext
	attrs := httpAttrs(httpRequest{
		method:        p.HTTPMethod,
		path:          p.Path,
		query:         encodeQuery(p.QueryStringParameters, p.MultiValueQueryStringParameters, true),
		route:         p.Resource,
		defaultScheme: schemeHTTPS,
		serverAddress: rc.DomainName,
		clientAddress: rc.Identity.SourceIP,
		protocol:      rc.Protocol,
		headers:       headers,
	})
	return event{isHTTP: true, route: p.Resource, headers: headers, attrs: attrs}
}

func (p *eventProbe) apiGatewayV2Event() event {
	headers := p.requestHeaders()
	rc := p.RequestContext
	// A route key is "<method> <path>".
	var route string
	if p.RouteKey != defaultRouteKey {
		_, route, _ = strings.Cut(p.RouteKey, " ")
	}
	attrs := httpAttrs(httpRequest{
		method:        rc.HTTP.Method,
		path:          p.RawPath,
		query:         httpsemconv.RedactQuery(p.RawQueryString),
		route:         route,
		defaultScheme: schemeHTTPS,
		serverAddress: rc.DomainName,
		clientAddress: rc.HTTP.SourceIP,
		protocol:      rc.HTTP.Protocol,
		headers:       headers,
	})
	return event{isHTTP: true, route: route, headers: headers, attrs: attrs}
}

func (p *eventProbe) albEvent() event {
	headers := p.requestHeaders()
	clientAddress := httpsemconv.ServerClientIP(headers.Get("X-Forwarded-For"))
	attrs := httpAttrs(httpRequest{
		method: p.HTTPMethod,
		path:   p.Path,
		// A load balancer does not decode the query parameters, so they are
		// not encoded again.
		query:         encodeQuery(p.QueryStringParameters, p.MultiValueQueryStringParameters, false),
		clientAddress: strings.TrimSpace(clientAddress),
		headers:       headers,
	})
	return event{isHTTP: true, headers: headers, attrs: attrs}
}

// httpRequest is the request of an HTTP event, normalized over the event
// sources.
type httpRequest struct {
	method string
	path   string
	query  string
	route  string
	// defaultScheme is used when X-Forwarded-Proto is missing or not http(s).
	defaultScheme string
	serverAddress string
	clientAddress string
	// protocol is the protocol with its version, such as HTTP/1.1.
	protocol string
	headers  http.Header
}

func httpAttrs(req httpRequest) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, httpEventAttrCapacity)

	// The known methods follow OTEL_INSTRUMENTATION_HTTP_KNOWN_METHODS. The
	// original is kept only when it is not what http.request.method says.
	method := httpsemconv.StandardizeHTTPMethod(req.method)
	attrs = append(attrs, semconv.HTTPRequestMethodKey.String(method))
	if req.method != "" && req.method != method {
		attrs = append(attrs, semconv.HTTPRequestMethodOriginal(req.method))
	}
	if req.path != "" {
		attrs = append(attrs, semconv.URLPath(req.path))
	}
	if req.query != "" {
		attrs = append(attrs, semconv.URLQuery(req.query))
	}
	if req.route != "" {
		attrs = append(attrs, semconv.HTTPRoute(req.route))
	}

	scheme := strings.ToLower(req.headers.Get("X-Forwarded-Proto"))
	if scheme != schemeHTTP && scheme != schemeHTTPS {
		scheme = req.defaultScheme
	}
	if scheme != "" {
		attrs = append(attrs, semconv.URLScheme(scheme))
	}

	address := req.serverAddress
	if address == "" {
		address, _ = httpsemconv.SplitHostPort(req.headers.Get("Host"))
	}
	if address != "" {
		attrs = append(attrs, semconv.ServerAddress(address))
		if port, err := strconv.Atoi(req.headers.Get("X-Forwarded-Port")); err == nil && port > 0 {
			attrs = append(attrs, semconv.ServerPort(port))
		}
	}
	if req.clientAddress != "" {
		attrs = append(attrs, semconv.ClientAddress(req.clientAddress))
	}
	if userAgent := req.headers.Get("User-Agent"); userAgent != "" {
		attrs = append(attrs, semconv.UserAgentOriginal(userAgent))
	}
	if name, version := httpsemconv.NetProtocol(req.protocol); name == protocolHTTP && version != "" {
		attrs = append(attrs, semconv.NetworkProtocolVersion(version))
	}
	return attrs
}

// encodeQuery rebuilds a query string from an event's parameter maps, sorted
// by key for a stable result. multi wins over single, which holds only the
// last value per key. escape is false for ALB, which passes keys and values
// encoded. Sensitive values are redacted.
func encodeQuery(single map[string]string, multi map[string][]string, escape bool) string {
	if len(multi) == 0 {
		if len(single) == 0 {
			return ""
		}
		multi = make(map[string][]string, len(single))
		for key, value := range single {
			multi[key] = []string{value}
		}
	}

	keys := make([]string, 0, len(multi))
	for key := range multi {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	pairs := make([]string, 0, len(keys))
	for _, key := range keys {
		name := key
		if escape {
			name = url.QueryEscape(key)
		}
		for _, value := range multi[key] {
			if escape {
				value = url.QueryEscape(value)
			}
			pairs = append(pairs, name+"="+value)
		}
	}
	// RedactQuery matches a key in its decoded form, which is the key itself
	// when it was escaped here and the name of the parameter for an ALB.
	return httpsemconv.RedactQuery(strings.Join(pairs, "&"))
}

// recordHTTPResponse records the status code of a proxy response. 5xx fails
// the span, as for any HTTP server span.
func recordHTTPResponse(span trace.Span, response io.Reader) {
	status, ok := responseStatusCode(response)
	if !ok {
		return
	}
	span.SetAttributes(httpsemconv.HTTPServerResponseTraceAttrs(status, 0)...)
	span.SetStatus(httpsemconv.HTTPServerStatus(status))
}

// responseStatusCode reads the status code of a buffered proxy response or of
// a streamed HTTP response without consuming either: the bytes belong to the
// Runtime API client.
func responseStatusCode(response io.Reader) (int, bool) {
	status, ok := streamedStatusCode(response)
	if !ok {
		buffered, isBuffered := response.(interface{ Bytes() []byte })
		if !isBuffered {
			return 0, false
		}
		var proxyResponse struct {
			StatusCode int `json:"statusCode"`
		}
		if err := json.Unmarshal(buffered.Bytes(), &proxyResponse); err != nil {
			return 0, false
		}
		status = proxyResponse.StatusCode
	}
	if status < minHTTPStatus || status > maxHTTPStatus {
		return 0, false
	}
	return status, true
}
