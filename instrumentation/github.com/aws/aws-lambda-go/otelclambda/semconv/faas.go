// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package semconv builds the name and the attributes of the span of an AWS
// Lambda invocation, following the FaaS semantic conventions and, for an HTTP
// event, the HTTP ones.
package semconv

import (
	"strings"

	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// invocationAttrCount is the most attributes TraceAttrs returns for an event
// that is not an HTTP request.
const invocationAttrCount = 6

// defaultSpanName names the span when the function name is unknown, as when
// the hook runs outside of Lambda.
const defaultSpanName = "lambda"

const (
	arnPartition = iota
	arnService
	arnRegion
	arnAccount
	arnResourceType
	arnFunction
	arnQualifier
)

// Request holds the fields used to build the span of an invocation.
type Request struct {
	// FunctionName is AWS_LAMBDA_FUNCTION_NAME.
	FunctionName string
	// FunctionVersion is AWS_LAMBDA_FUNCTION_VERSION.
	FunctionVersion string
	// RequestID and InvokedARN come from the Lambda context of the
	// invocation. Both are empty without one.
	RequestID  string
	InvokedARN string
	// ColdStart is true for the first invocation of an execution environment
	// that was not initialized ahead of time.
	ColdStart bool
	// HTTP is the request of an HTTP event. It is nil for any other event.
	HTTP *HTTPRequest
}

// functionARN is a Lambda function ARN split at its colons:
// arn:<partition>:lambda:<region>:<account>:function:<name>[:<qualifier>].
type functionARN struct {
	account     string
	function    string
	qualified   bool
	unqualified string
}

func parseFunctionARN(arn string) (functionARN, bool) {
	parts := strings.Split(strings.TrimPrefix(arn, "arn:"), ":")
	if !strings.HasPrefix(arn, "arn:") || len(parts) <= arnFunction || len(parts) > arnQualifier+1 {
		return functionARN{}, false
	}
	if parts[arnService] != "lambda" || parts[arnResourceType] != "function" || parts[arnFunction] == "" {
		return functionARN{}, false
	}
	parsed := functionARN{
		account:     parts[arnAccount],
		function:    parts[arnFunction],
		qualified:   len(parts) == arnQualifier+1,
		unqualified: arn,
	}
	if parsed.qualified {
		parsed.unqualified = arn[:strings.LastIndexByte(arn, ':')]
	}
	return parsed, true
}

// resourceID returns arn with its qualifier replaced by version: an alias
// moves between versions, and cloud.resource_id names the version that ran.
// An unqualified ARN is returned unchanged.
func (a functionARN) resourceID(arn, version string) string {
	if !a.qualified || version == "" {
		return arn
	}
	return a.unqualified + ":" + version
}

// SpanName is the route of an HTTP event that has one, and the name of the
// function otherwise. The name of the function is read from the invoked ARN
// when req does not have it.
func SpanName(req Request) string {
	if req.HTTP != nil && req.HTTP.Route != "" {
		return req.HTTP.Route
	}
	if req.FunctionName != "" {
		return req.FunctionName
	}
	if arn, ok := parseFunctionARN(req.InvokedARN); ok {
		return arn.function
	}
	return defaultSpanName
}

// TraceAttrs returns the attributes of the invocation span: the FaaS, AWS and
// cloud attributes of the invocation, followed by the HTTP attributes of an
// HTTP event.
func TraceAttrs(req Request) []attribute.KeyValue {
	capacity := invocationAttrCount
	if req.HTTP != nil {
		capacity += httpAttrCount
	}
	attrs := make([]attribute.KeyValue, 0, capacity)
	attrs = append(attrs, trigger(req), semconv.FaaSColdstart(req.ColdStart))
	attrs = appendInvocationAttrs(attrs, req)
	if req.HTTP != nil {
		attrs = appendHTTPAttrs(attrs, *req.HTTP)
	}
	return attrs
}

func trigger(req Request) attribute.KeyValue {
	if req.HTTP != nil {
		return semconv.FaaSTriggerHTTP
	}
	return semconv.FaaSTriggerOther
}

// appendInvocationAttrs appends the attributes read from the Lambda context.
func appendInvocationAttrs(attrs []attribute.KeyValue, req Request) []attribute.KeyValue {
	if req.RequestID != "" {
		attrs = append(attrs, semconv.FaaSInvocationID(req.RequestID))
	}
	if req.InvokedARN == "" {
		return attrs
	}
	attrs = append(attrs, semconv.AWSLambdaInvokedARN(req.InvokedARN))
	arn, ok := parseFunctionARN(req.InvokedARN)
	if !ok {
		return append(attrs, semconv.CloudResourceID(req.InvokedARN))
	}
	attrs = append(attrs, semconv.CloudResourceID(arn.resourceID(req.InvokedARN, req.FunctionVersion)))
	if arn.account != "" {
		attrs = append(attrs, semconv.CloudAccountID(arn.account))
	}
	return attrs
}
