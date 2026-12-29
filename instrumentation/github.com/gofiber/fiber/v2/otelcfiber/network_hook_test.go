// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func TestProtocolAttributesAreRecorded(t *testing.T) {
	tests := []struct {
		name        string
		proto       string
		wantVersion string
		wantName    string
	}{
		{name: "HTTP/1.1 omits protocol name", proto: "HTTP/1.1", wantVersion: "1.1"},
		{name: "non-HTTP protocol records name", proto: "SPDY/3", wantVersion: "3", wantName: "spdy"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			spans := runRequest(t, recorder, fiber.MethodGet, "/", func(app *fiber.App) {
				app.Get("/", func(c *fiber.Ctx) error {
					c.Request().Header.SetProtocol(tt.proto)
					ictx := hooktest.NewMockHookContext(app, c)
					BeforeNext(ictx, app, c)
					err := c.SendString("ok")
					AfterNext(ictx, true, nil)
					return err
				})
			})

			require.Len(t, spans, 1)
			attrs := attrsOf(t, spans[0])

			assert.Equal(t, tt.wantVersion, attrs["network.protocol.version"].AsString())
			if tt.wantName == "" {
				assert.NotContains(t, attrs, attribute.Key("network.protocol.name"))
				return
			}
			assert.Equal(t, tt.wantName, attrs["network.protocol.name"].AsString())
		})
	}
}

// app.Test serves requests over Fiber's in-process testConn, whose remote
// address is the 0.0.0.0:0 placeholder. It carries no peer information and
// must not be recorded as one.
func TestPlaceholderPeerFromAppTestIsOmitted(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/", func(app *fiber.App) {
		app.Get("/", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			return err
		})
	})

	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])

	assert.NotContains(t, attrs, attribute.Key("network.peer.address"))
	assert.NotContains(t, attrs, attribute.Key("network.peer.port"))
	assert.Equal(t, "1.1", attrs["network.protocol.version"].AsString())
}

func TestPeerAddressAndPortFromConnection(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/", func(app *fiber.App) {
		app.Get("/", func(c *fiber.Ctx) error {
			c.Context().SetRemoteAddr(&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 54321})
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			return err
		})
	})

	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])

	assert.Equal(t, "127.0.0.1", attrs["network.peer.address"].AsString())
	assert.Equal(t, int64(54321), attrs["network.peer.port"].AsInt64())
}
