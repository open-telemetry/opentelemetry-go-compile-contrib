//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package requestconfig

import (
	"context"
	"io"
	"net/http"
	"net/url"
	_ "unsafe"
)

// This file is added to package requestconfig at compile time. The hooks receive
// *RequestConfig as `any` because internal/requestconfig is an internal package,
// so this file provides accessors to its fields.

//go:linkname otelcSetRequestConfigRequestAccessors go.opentelemetry.io/otelc-contrib/instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic.setRequestConfigRequestAccessors
func otelcSetRequestConfigRequestAccessors(
	request func(any) *http.Request,
	setRequestContext func(any, context.Context),
	effectiveURL func(any) *url.URL,
)

//go:linkname otelcSetRequestConfigBodyAccessors go.opentelemetry.io/otelc-contrib/instrumentation/github.com/anthropics/anthropic-sdk-go/otelcanthropic.setRequestConfigBodyAccessors
func otelcSetRequestConfigBodyAccessors(
	body func(any) io.Reader,
	setBody func(any, io.Reader),
	responseBodyInto func(any) any,
)

func init() {
	otelcSetRequestConfigRequestAccessors(
		func(v any) *http.Request {
			if cfg, ok := v.(*RequestConfig); ok && cfg != nil {
				return cfg.Request
			}
			return nil
		},
		func(v any, ctx context.Context) {
			if cfg, ok := v.(*RequestConfig); ok && cfg != nil {
				cfg.Context = ctx
				if cfg.Request != nil {
					cfg.Request = cfg.Request.WithContext(ctx)
				}
			}
		},
		func(v any) *url.URL {
			cfg, ok := v.(*RequestConfig)
			if !ok || cfg == nil {
				return nil
			}
			if cfg.Request != nil && cfg.Request.URL != nil && cfg.Request.URL.Host != "" {
				return cfg.Request.URL
			}
			if cfg.BaseURL != nil {
				return cfg.BaseURL
			}
			return cfg.DefaultBaseURL
		},
	)
	otelcSetRequestConfigBodyAccessors(
		func(v any) io.Reader {
			if cfg, ok := v.(*RequestConfig); ok && cfg != nil {
				return cfg.Body
			}
			return nil
		},
		func(v any, r io.Reader) {
			if cfg, ok := v.(*RequestConfig); ok && cfg != nil {
				cfg.Body = r
			}
		},
		func(v any) any {
			if cfg, ok := v.(*RequestConfig); ok && cfg != nil {
				return cfg.ResponseBodyInto
			}
			return nil
		},
	)
}
