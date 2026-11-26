// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package semconv

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
)

func attrMap(attrs []attribute.KeyValue) map[string]any {
	m := make(map[string]any, len(attrs))
	for _, attr := range attrs {
		m[string(attr.Key)] = attr.Value.AsInterface()
	}
	return m
}

func TestParseFunctionARN(t *testing.T) {
	tests := []struct {
		arn          string
		wantOK       bool
		wantAccount  string
		wantFunction string
		wantQualifed bool
	}{
		{
			arn:          "arn:aws:lambda:eu-west-1:123456789012:function:orders",
			wantOK:       true,
			wantAccount:  "123456789012",
			wantFunction: "orders",
		},
		{
			arn:          "arn:aws:lambda:eu-west-1:123456789012:function:orders:live",
			wantOK:       true,
			wantAccount:  "123456789012",
			wantFunction: "orders",
			wantQualifed: true,
		},
		{
			arn:          "arn:aws-us-gov:lambda:us-gov-west-1:123456789012:function:orders:$LATEST",
			wantOK:       true,
			wantAccount:  "123456789012",
			wantFunction: "orders",
			wantQualifed: true,
		},
		{arn: ""},
		{arn: "orders"},
		{arn: "arn:aws:lambda:eu-west-1:123456789012:function"},
		{arn: "arn:aws:lambda:eu-west-1:123456789012:function:"},
		{arn: "arn:aws:lambda:eu-west-1:123456789012:function:orders:live:extra"},
		{arn: "arn:aws:lambda:eu-west-1:123456789012:layer:orders"},
		{arn: "arn:aws:s3:eu-west-1:123456789012:function:orders"},
		{arn: "aws:lambda:eu-west-1:123456789012:function:orders:live"},
	}
	for _, tt := range tests {
		t.Run(tt.arn, func(t *testing.T) {
			got, ok := parseFunctionARN(tt.arn)

			require.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.wantAccount, got.account)
			assert.Equal(t, tt.wantFunction, got.function)
			assert.Equal(t, tt.wantQualifed, got.qualified)
		})
	}
}

func TestTraceAttrs(t *testing.T) {
	const unqualified = "arn:aws:lambda:eu-west-1:123456789012:function:orders"

	tests := []struct {
		name string
		req  Request
		want map[string]any
	}{
		{
			name: "no Lambda context",
			req:  Request{FunctionName: "orders", FunctionVersion: "12"},
			want: map[string]any{
				"faas.trigger":   "other",
				"faas.coldstart": false,
			},
		},
		{
			name: "cold start",
			req:  Request{ColdStart: true},
			want: map[string]any{
				"faas.trigger":   "other",
				"faas.coldstart": true,
			},
		},
		{
			name: "alias is replaced by the version",
			req:  Request{RequestID: "id", InvokedARN: unqualified + ":live", FunctionVersion: "12"},
			want: map[string]any{
				"faas.trigger":           "other",
				"faas.coldstart":         false,
				"faas.invocation_id":     "id",
				"aws.lambda.invoked_arn": unqualified + ":live",
				"cloud.resource_id":      unqualified + ":12",
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name: "unqualified ARN stays unqualified",
			req:  Request{InvokedARN: unqualified, FunctionVersion: "$LATEST"},
			want: map[string]any{
				"faas.trigger":           "other",
				"faas.coldstart":         false,
				"aws.lambda.invoked_arn": unqualified,
				"cloud.resource_id":      unqualified,
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name: "qualifier is kept when the version is unknown",
			req:  Request{InvokedARN: unqualified + ":live"},
			want: map[string]any{
				"faas.trigger":           "other",
				"faas.coldstart":         false,
				"aws.lambda.invoked_arn": unqualified + ":live",
				"cloud.resource_id":      unqualified + ":live",
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name: "an ARN that does not parse is used as it is",
			req:  Request{InvokedARN: "orders", FunctionVersion: "12"},
			want: map[string]any{
				"faas.trigger":           "other",
				"faas.coldstart":         false,
				"aws.lambda.invoked_arn": "orders",
				"cloud.resource_id":      "orders",
			},
		},
		{
			name: "HTTP event",
			req: Request{
				RequestID: "id",
				HTTP:      &HTTPRequest{Method: "GET", Path: "/pets/7", Route: "/pets/{id}"},
			},
			want: map[string]any{
				"faas.trigger":        "http",
				"faas.coldstart":      false,
				"faas.invocation_id":  "id",
				"http.request.method": "GET",
				"http.route":          "/pets/{id}",
				"url.path":            "/pets/7",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TraceAttrs(tt.req)
			assert.Equal(t, tt.want, attrMap(got))
			// Every attribute is set once.
			assert.Len(t, got, len(tt.want))
			if tt.req.HTTP == nil {
				assert.LessOrEqual(t, len(got), invocationAttrCount)
			}
		})
	}
}

func TestSpanName(t *testing.T) {
	const arn = "arn:aws:lambda:eu-west-1:123456789012:function:orders:live"

	tests := []struct {
		name string
		req  Request
		want string
	}{
		{
			name: "function name",
			req:  Request{FunctionName: "checkout", InvokedARN: arn},
			want: "checkout",
		},
		{
			name: "route of an HTTP event",
			req:  Request{FunctionName: "checkout", HTTP: &HTTPRequest{Method: "GET", Route: "/pets/{id}"}},
			want: "/pets/{id}",
		},
		{
			name: "function name for an HTTP event without a route",
			req:  Request{FunctionName: "checkout", HTTP: &HTTPRequest{Method: "GET", Path: "/pets/7"}},
			want: "checkout",
		},
		{
			name: "function name from the invoked ARN",
			req:  Request{InvokedARN: arn},
			want: "orders",
		},
		{
			name: "invoked ARN that does not parse",
			req:  Request{InvokedARN: "orders"},
			want: "lambda",
		},
		{
			name: "nothing known",
			want: "lambda",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, SpanName(tt.req))
		})
	}
}
