// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func TestAfterServeHTTPEndsBaggageScope(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
	initOnce = sync.Once{}
	previousPropagator := otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTextMapPropagator(previousPropagator) })
	setupTestTracer(t)
	otel.SetTextMapPropagator(propagation.Baggage{})

	req := httptest.NewRequest(http.MethodGet, "http://example.com", nil).WithContext(t.Context())
	req.Header.Set("Baggage", "tenant=request")
	writer := httptest.NewRecorder()
	ictx := hooktest.NewMockHookContext(nil, writer, req)
	BeforeServeHTTP(ictx, nil, writer, req)

	data, ok := ictx.GetData().(*hookData)
	require.True(t, ok)
	require.NotNil(t, data.baggageScope)
	require.NotNil(t, data.baggageScope.Clone(), "request scope must be live before After")

	AfterServeHTTP(ictx)
	require.Nil(t, data.baggageScope.Clone(), "After must invalidate the request scope")
}
