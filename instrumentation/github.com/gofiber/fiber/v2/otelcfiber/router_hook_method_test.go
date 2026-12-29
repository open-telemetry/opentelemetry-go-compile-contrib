// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func TestCustomRequestMethodNormalizesToOther(t *testing.T) {
	tests := []struct {
		name         string
		target       string
		matched      bool
		wantStatus   int
		wantSpanName string
		wantRoute    string
	}{
		{
			name:         "matched route",
			target:       "/purge/42",
			matched:      true,
			wantStatus:   fiber.StatusOK,
			wantSpanName: "HTTP /purge/:id",
			wantRoute:    "/purge/:id",
		},
		{
			name:         "unmatched route",
			target:       "/missing",
			matched:      false,
			wantStatus:   fiber.StatusNotFound,
			wantSpanName: "HTTP",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			app := fiber.New(fiber.Config{
				RequestMethods: []string{fiber.MethodGet, "PURGE"},
			})
			app.Use(func(c *fiber.Ctx) error {
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				err := nextFrame(app, c, tt.matched, c.Next)
				AfterNext(ictx, true, err)
				return err
			})
			app.Add("PURGE", "/purge/:id", func(c *fiber.Ctx) error {
				return c.SendString("ok")
			})

			req := httptest.NewRequest("PURGE", tt.target, nil)
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tt.wantStatus, resp.StatusCode)

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			attrs := attrsOf(t, span)

			assert.Equal(t, tt.wantSpanName, span.Name())
			assert.Equal(t, "_OTHER", attrs["http.request.method"].AsString())
			assert.Equal(t, "PURGE", attrs["http.request.method_original"].AsString())
			if tt.wantRoute == "" {
				assert.NotContains(t, attrs, attribute.Key("http.route"))
			} else {
				assert.Equal(t, tt.wantRoute, attrs["http.route"].AsString())
			}
			assert.Equal(t, int64(tt.wantStatus), attrs["http.response.status_code"].AsInt64())
			assert.Equal(t, codes.Unset, span.Status().Code)
		})
	}
}
