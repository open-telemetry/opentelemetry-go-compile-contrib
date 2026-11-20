// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package otelclambda

import (
	"testing"

	"github.com/aws/aws-lambda-go/lambdacontext"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestAppendInvocationAttrs(t *testing.T) {
	const unqualified = "arn:aws:lambda:eu-west-1:123456789012:function:orders"

	tests := []struct {
		name    string
		lc      *lambdacontext.LambdaContext
		version string
		want    map[string]any
	}{
		{
			name: "no Lambda context",
			want: map[string]any{},
		},
		{
			name: "empty Lambda context",
			lc:   &lambdacontext.LambdaContext{},
			want: map[string]any{},
		},
		{
			name:    "alias is replaced by the version",
			lc:      &lambdacontext.LambdaContext{AwsRequestID: "id", InvokedFunctionArn: unqualified + ":live"},
			version: "12",
			want: map[string]any{
				"faas.invocation_id":     "id",
				"aws.lambda.invoked_arn": unqualified + ":live",
				"cloud.resource_id":      unqualified + ":12",
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name:    "unqualified ARN stays unqualified",
			lc:      &lambdacontext.LambdaContext{InvokedFunctionArn: unqualified},
			version: "$LATEST",
			want: map[string]any{
				"aws.lambda.invoked_arn": unqualified,
				"cloud.resource_id":      unqualified,
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name: "qualifier is kept when the version is unknown",
			lc:   &lambdacontext.LambdaContext{InvokedFunctionArn: unqualified + ":live"},
			want: map[string]any{
				"aws.lambda.invoked_arn": unqualified + ":live",
				"cloud.resource_id":      unqualified + ":live",
				"cloud.account.id":       "123456789012",
			},
		},
		{
			name:    "an ARN that does not parse is used as it is",
			lc:      &lambdacontext.LambdaContext{InvokedFunctionArn: "orders"},
			version: "12",
			want: map[string]any{
				"aws.lambda.invoked_arn": "orders",
				"cloud.resource_id":      "orders",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appendInvocationAttrs(nil, tt.lc, tt.version)
			assert.Equal(t, tt.want, stringAttrs(got))
			assert.LessOrEqual(t, len(got)+2, invocationAttrCount)
		})
	}
}
