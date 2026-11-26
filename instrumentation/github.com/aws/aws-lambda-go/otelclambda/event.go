// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package awslambda

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"

	lambdasemconv "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/aws/aws-lambda-go/otelclambda/semconv"
	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
)

const (
	payloadFormatV2 = "2.0"
	// defaultRouteKey is the catch-all route key of HTTP APIs and function URLs;
	// it names no route.
	defaultRouteKey = "$default"

	// schemeHTTPS is the scheme of every request that API Gateway and
	// function URLs accept.
	schemeHTTPS = "https"
)

// requestContextKey is a cheap pre-check: every HTTP event has it, so a
// payload without it is not decoded.
var requestContextKey = []byte(`"requestContext"`) //nolint:gochecknoglobals // constant byte pattern

// event is what the span needs from the payload of an invocation.
type event struct {
	// request is the request of an HTTP event. It is nil for any other event.
	request *lambdasemconv.HTTPRequest
	// headers carry the remote parent of an HTTP event.
	headers http.Header
}

func (e event) isHTTP() bool {
	return e.request != nil
}

func httpEvent(req lambdasemconv.HTTPRequest) event {
	return event{request: &req, headers: req.Headers}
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
	rc := p.RequestContext
	return httpEvent(lambdasemconv.HTTPRequest{
		Method:        p.HTTPMethod,
		Path:          p.Path,
		Query:         encodeQuery(p.QueryStringParameters, p.MultiValueQueryStringParameters, true),
		Route:         p.Resource,
		DefaultScheme: schemeHTTPS,
		ServerAddress: rc.DomainName,
		ClientAddress: rc.Identity.SourceIP,
		Protocol:      rc.Protocol,
		Headers:       p.requestHeaders(),
	})
}

func (p *eventProbe) apiGatewayV2Event() event {
	rc := p.RequestContext
	// A route key is "<method> <path>".
	var route string
	if p.RouteKey != defaultRouteKey {
		_, route, _ = strings.Cut(p.RouteKey, " ")
	}
	return httpEvent(lambdasemconv.HTTPRequest{
		Method:        rc.HTTP.Method,
		Path:          p.RawPath,
		Query:         p.RawQueryString,
		Route:         route,
		DefaultScheme: schemeHTTPS,
		ServerAddress: rc.DomainName,
		ClientAddress: rc.HTTP.SourceIP,
		Protocol:      rc.HTTP.Protocol,
		Headers:       p.requestHeaders(),
	})
}

func (p *eventProbe) albEvent() event {
	headers := p.requestHeaders()
	clientAddress := httpsemconv.ServerClientIP(headers.Get("X-Forwarded-For"))
	return httpEvent(lambdasemconv.HTTPRequest{
		Method: p.HTTPMethod,
		Path:   p.Path,
		// A load balancer does not decode the query parameters, so they are
		// not encoded again.
		Query:         encodeQuery(p.QueryStringParameters, p.MultiValueQueryStringParameters, false),
		ClientAddress: strings.TrimSpace(clientAddress),
		Headers:       headers,
	})
}

// encodeQuery rebuilds a query string from an event's parameter maps, sorted
// by key for a stable result. multi wins over single, which holds only the
// last value per key. escape is false for ALB, which passes keys and values
// encoded. The result is a raw query string: the semconv package redacts it.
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
	return strings.Join(pairs, "&")
}
