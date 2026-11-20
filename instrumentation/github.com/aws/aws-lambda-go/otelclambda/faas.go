// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelclambda

import (
	"strings"

	"github.com/aws/aws-lambda-go/lambdacontext"
	"go.opentelemetry.io/otel/attribute"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
)

// invocationAttrCount is the number of attributes that appendInvocationAttrs
// and the caller add on top of the event attributes.
const invocationAttrCount = 6

const (
	arnPartition = iota
	arnService
	arnRegion
	arnAccount
	arnResourceType
	arnFunction
	arnQualifier
)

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

// appendInvocationAttrs appends the attributes read from the Lambda context.
// version is AWS_LAMBDA_FUNCTION_VERSION.
func appendInvocationAttrs(
	attrs []attribute.KeyValue,
	lc *lambdacontext.LambdaContext,
	version string,
) []attribute.KeyValue {
	if lc == nil {
		return attrs
	}
	if lc.AwsRequestID != "" {
		attrs = append(attrs, semconv.FaaSInvocationID(lc.AwsRequestID))
	}
	invokedARN := lc.InvokedFunctionArn
	if invokedARN == "" {
		return attrs
	}
	attrs = append(attrs, semconv.AWSLambdaInvokedARN(invokedARN))
	arn, ok := parseFunctionARN(invokedARN)
	if !ok {
		return append(attrs, semconv.CloudResourceID(invokedARN))
	}
	attrs = append(attrs, semconv.CloudResourceID(arn.resourceID(invokedARN, version)))
	if arn.account != "" {
		attrs = append(attrs, semconv.CloudAccountID(arn.account))
	}
	return attrs
}
