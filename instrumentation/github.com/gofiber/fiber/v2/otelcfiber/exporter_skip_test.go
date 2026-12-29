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

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

const testExporterUserAgent = "OTel OTLP Exporter Go/1.47.0"

func TestOTELExporterRequestCreatesNoSpan(t *testing.T) {
	recorder := newRecordingTracer(t)

	var hookData any = "unset"
	var localsDuring any = "unset"
	var localsAfter any = "unset"
	app := fiber.New()
	app.Get("/hello/:name", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		hookData = ictx.GetData()
		localsDuring = c.Locals(stateLocalKey)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)
		localsAfter = c.Locals(stateLocalKey)
		return err
	})

	req := httptest.NewRequest(fiber.MethodGet, "/hello/world", nil)
	req.Header.Set(fiber.HeaderUserAgent, testExporterUserAgent)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Empty(t, recorder.Ended(), "exporter request must not create a span")
	assert.Equal(t, skipFrame{}, hookData, "outermost skipped frame must record skip sentinel")
	assert.Equal(t, skipState{}, localsDuring, "skipped request must store skip sentinel rather than requestState")
	assert.Nil(t, localsAfter, "outermost AfterNext must clear skip sentinel from Locals")
}

// An exporter request that passes through app.Use re-enters (*App).next when
// the middleware calls c.Next(). The outermost skip decision must stay sticky
// across re-entries even when middleware deletes or rewrites User-Agent.
func TestOTELExporterRequestThroughMiddlewareCreatesNoSpan(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*fiber.Ctx)
	}{
		{
			name:   "unchanged user agent",
			mutate: func(*fiber.Ctx) {},
		},
		{
			name: "deleted user agent",
			mutate: func(c *fiber.Ctx) {
				c.Request().Header.Del(fiber.HeaderUserAgent)
			},
		},
		{
			name: "rewritten user agent",
			mutate: func(c *fiber.Ctx) {
				c.Request().Header.Set(fiber.HeaderUserAgent, "Go-http-client/1.1")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			var outerData any = "unset"
			var innerData any = "unset"
			var localsInHandler any = "unset"
			var localsAfterChild any = "unset"
			var localsAfterOuter any = "unset"
			app := fiber.New()
			app.Use(func(c *fiber.Ctx) error {
				outer := hooktest.NewMockHookContext(app, c)
				BeforeNext(outer, app, c)
				outerData = outer.GetData()

				tt.mutate(c)

				inner := hooktest.NewMockHookContext(app, c)
				BeforeNext(inner, app, c)
				innerData = inner.GetData()
				err := c.Next()
				AfterNext(inner, true, err)
				localsAfterChild = c.Locals(stateLocalKey)

				AfterNext(outer, true, err)
				localsAfterOuter = c.Locals(stateLocalKey)
				return err
			})
			app.Get("/hello/:name", func(c *fiber.Ctx) error {
				localsInHandler = c.Locals(stateLocalKey)
				return c.SendString("ok")
			})

			req := httptest.NewRequest(fiber.MethodGet, "/hello/world", nil)
			req.Header.Set(fiber.HeaderUserAgent, testExporterUserAgent)
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			assert.Empty(t, recorder.Ended(), "exporter request through middleware must not create a span")
			assert.Equal(t, skipFrame{}, outerData, "outermost skipped frame must record skip sentinel")
			assert.Nil(t, innerData, "re-entered skipped frame must not attach hook data")
			assert.Equal(t, skipState{}, localsInHandler, "handler must see skip sentinel, not requestState")
			assert.Equal(t, skipState{}, localsAfterChild,
				"child AfterNext must keep skip sentinel until outermost ends")
			assert.Nil(t, localsAfterOuter, "outermost AfterNext must clear skip sentinel from Locals")
		})
	}
}

func TestNormalAndEmptyUserAgentRequestsCreateSpans(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
	}{
		{name: "normal client user agent", userAgent: "Go-http-client/1.1"},
		{name: "empty user agent", userAgent: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			var locals any = "unset"
			app := fiber.New()
			app.Get("/hello/:name", func(c *fiber.Ctx) error {
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				locals = c.Locals(stateLocalKey)
				err := c.SendString("ok")
				AfterNext(ictx, true, nil)
				return err
			})

			req := httptest.NewRequest(fiber.MethodGet, "/hello/world", nil)
			if tt.userAgent != "" {
				req.Header.Set(fiber.HeaderUserAgent, tt.userAgent)
			}
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			spans := recorder.Ended()
			require.Len(t, spans, 1, "a non-exporter request must still create a span")
			assert.IsType(t, (*requestState)(nil), locals, "a non-exporter request must still create request state")
			attrs := attrsOf(t, spans[0])
			if tt.userAgent == "" {
				assert.NotContains(t, attrs, attribute.Key("user_agent.original"))
			} else {
				assert.Equal(t, tt.userAgent, attrs["user_agent.original"].AsString())
			}
		})
	}
}

func TestOTELExporterSkipIgnoresZeroCtx(t *testing.T) {
	recorder := newRecordingTracer(t)
	app := fiber.New()

	skippedZeroCtx := hooktest.NewMockHookContext(app, &fiber.Ctx{})
	skippedZeroCtx.SetData(skipFrame{})
	AfterNext(skippedZeroCtx, true, nil)

	assert.Empty(t, recorder.Ended())
}
