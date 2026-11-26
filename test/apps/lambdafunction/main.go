// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal AWS Lambda function for integration testing.
// This function is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-lambda-go/lambdaurl"
	"go.opentelemetry.io/contrib/propagators/autoprop"
	"go.opentelemetry.io/contrib/propagators/aws/xray"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// The tests set REGISTER_XRAY_LAMBDA for an application that registers its own
// xray-lambda propagator, as autoprop does not know the name.
func init() {
	if os.Getenv("REGISTER_XRAY_LAMBDA") == "true" {
		autoprop.RegisterTextMapPropagator("xray-lambda", lambdaXRay{})
	}
}

// lambdaXRay is an xray-lambda propagator as an application can register it.
// When the carrier holds no parent, it reads the X-Ray trace header of the
// invocation from the handler context, where aws-lambda-go stores it under a
// plain string key. _X_AMZN_TRACE_ID is not read: aws-lambda-go does not set
// it when one execution environment serves concurrent invocations.
type lambdaXRay struct {
	xray.Propagator
}

func (p lambdaXRay) Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	ctx = p.Propagator.Extract(ctx, carrier)
	if trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	header, _ := ctx.Value("x-amzn-trace-id").(string)
	if header == "" {
		return ctx
	}
	return p.Propagator.Extract(ctx, propagation.MapCarrier{"X-Amzn-Trace-Id": header})
}

// request is the part of the event that selects what the handler does. The
// tests add the action field to the events they send.
type request struct {
	Action string `json:"action"`
}

type response struct {
	StatusCode int    `json:"statusCode"`
	Body       string `json:"body"`
}

// callDownstream makes one outbound HTTP request, so that the tests can check
// that a client span becomes a child of the invocation span.
func callDownstream(ctx context.Context) error {
	url := os.Getenv("DOWNSTREAM_URL")
	if url == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func handle(ctx context.Context, req request) (response, error) {
	switch req.Action {
	case "error":
		return response{}, errors.New("handler failed")
	case "panic":
		panic("handler panicked")
	case "server-error":
		return response{StatusCode: http.StatusBadGateway, Body: "bad gateway"}, nil
	}
	if err := callDownstream(ctx); err != nil {
		return response{}, fmt.Errorf("downstream call failed: %w", err)
	}
	return response{StatusCode: http.StatusOK, Body: "ok"}, nil
}

// stream answers a function URL in response streaming mode. It calls the
// downstream service after the status code is sent, so that the call happens
// while the response is streamed.
func stream(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusBadGateway)
	_, _ = io.WriteString(w, "streamed ")
	if err := callDownstream(r.Context()); err != nil {
		_, _ = io.WriteString(w, err.Error())
		return
	}
	_, _ = io.WriteString(w, "response")
}

func main() {
	if os.Getenv("STREAM_RESPONSE") == "true" {
		lambdaurl.Start(http.HandlerFunc(stream))
		return
	}
	lambda.Start(handle)
}
