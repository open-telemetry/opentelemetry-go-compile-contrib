// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// Sensitive query parameter values (including percent-encoded keys passed
// through Fiber's raw QueryString) must be redacted in the url.query span
// attribute recorded by the hook, while non-sensitive queries stay unchanged.
func TestSpanRecordsRedactedQuery(t *testing.T) {
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{
			name:   "plain and percent-encoded sensitive keys are redacted",
			target: "/search?ok=1&sig=secret&s%69g=hidden",
			want:   "ok=1&sig=REDACTED&s%69g=REDACTED",
		},
		{
			name:   "query without sensitive keys is kept",
			target: "/search?q=opentelemetry&page=2",
			want:   "q=opentelemetry&page=2",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			spans := runRequest(t, recorder, fiber.MethodGet, tt.target, func(app *fiber.App) {
				app.Get("/search", func(c *fiber.Ctx) error {
					// Stand in for the trampoline around (*App).next.
					ictx := hooktest.NewMockHookContext(app, c)
					BeforeNext(ictx, app, c)
					err := c.SendString("ok")
					AfterNext(ictx, true, nil)
					return err
				})
			})

			require.Len(t, spans, 1)
			attrs := attrsOf(t, spans[0])
			assert.Equal(t, tt.want, attrs["url.query"].AsString())
			assert.Equal(t, "/search", attrs["url.path"].AsString())
			assert.Equal(t, "GET /search", spans[0].Name())
		})
	}
}
