// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// TestBeforeServerServeHTTP verifies the Go 1.28 (*http.Server).serveHTTP hook:
// its signature accepts the receiver and the extra arguments added in Go 1.28,
// and the before/after pair still builds and ends a server span with the
// handled status code.
func TestBeforeServerServeHTTP(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	sr, _ := setupTestTracer(t)
	setupTestMeter(t)

	req := httptest.NewRequest(http.MethodGet, "http://example.com/api/items", nil)
	srv := &http.Server{}
	mockCtx := hooktest.NewMockHookContext()

	BeforeServerServeHTTP(
		mockCtx,
		srv,
		httptest.NewRecorder(),
		req,
		false,
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
	)

	assert.Empty(t, sr.Ended(), "span should not be ended in the before hook")
	data, ok := mockCtx.GetData().(*hookData)
	require.True(t, ok, "hook data should be stored")
	require.NotNil(t, data)
	require.NotNil(t, data.span)

	wrapped, ok := mockCtx.GetParam(responseWriterIndex).(http.ResponseWriter)
	require.True(t, ok, "response writer should be wrapped")
	wrapper, ok := wrapped.(*writerWrapper)
	require.True(t, ok)

	updatedReq, ok := mockCtx.GetParam(requestIndex).(*http.Request)
	require.True(t, ok, "request should be updated with span context")
	assert.True(t, trace.SpanContextFromContext(updatedReq.Context()).IsValid())

	wrapper.WriteHeader(http.StatusCreated)
	AfterServeHTTP(mockCtx)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	assert.Equal(t, trace.SpanKindServer, span.SpanKind())
	assert.Equal(t, "GET", span.Name())
	assert.Contains(t, span.Attributes(), semconv.HTTPResponseStatusCode(http.StatusCreated))
	assert.Equal(t, codes.Unset, span.Status().Code)
}

func TestBeforeServerServeHTTP_DisabledAndNilSafe(t *testing.T) {
	tests := []struct {
		name     string
		setupEnv func(t *testing.T)
		request  *http.Request
	}{
		{
			name: "instrumentation disabled",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "nethttp")
			},
			request: httptest.NewRequest(http.MethodGet, "http://example.com/path", nil),
		},
		{
			name: "nil request",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			request: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			initOnce = sync.Once{}
			tt.setupEnv(t)
			sr, _ := setupTestTracer(t)
			setupTestMeter(t)

			mockCtx := hooktest.NewMockHookContext()
			require.NotPanics(t, func() {
				BeforeServerServeHTTP(mockCtx, &http.Server{}, httptest.NewRecorder(), tt.request, false, nil)
			})
			assert.Nil(t, mockCtx.GetData(), "no hook data should be stored")
			assert.Empty(t, sr.Ended())
		})
	}
}
