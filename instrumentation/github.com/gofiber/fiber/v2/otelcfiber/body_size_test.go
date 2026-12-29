// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

type countingReader struct {
	reader    io.Reader
	bytesRead int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.bytesRead += int64(n)
	return n, err
}

func runBodyTestRequest(
	t *testing.T,
	recorder *tracetest.SpanRecorder,
	req *http.Request,
	handle func(*fiber.Ctx) error,
) []sdktrace.ReadOnlySpan {
	t.Helper()

	app := fiber.New()
	app.Add(req.Method, req.URL.Path, func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := handle(c)
		AfterNext(ictx, true, err)
		return err
	})

	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	return recorder.Ended()
}

func TestRecordsRequestBodyAndResponseBodySize(t *testing.T) {
	recorder := newRecordingTracer(t)
	const (
		requestBody  = "request payload"
		responseBody = "response payload"
	)

	req := httptest.NewRequest(fiber.MethodPost, "/echo", strings.NewReader(requestBody))
	spans := runBodyTestRequest(t, recorder, req, func(c *fiber.Ctx) error {
		return c.SendString(responseBody)
	})

	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])
	require.Contains(t, attrs, semconv.HTTPRequestBodySizeKey)
	require.Contains(t, attrs, semconv.HTTPResponseBodySizeKey)
	assert.Equal(t, int64(len(requestBody)), attrs[semconv.HTTPRequestBodySizeKey].AsInt64())
	assert.Equal(t, int64(len(responseBody)), attrs[semconv.HTTPResponseBodySizeKey].AsInt64())
}

func TestCompressedRequestBodySizeUsesTransferredBytes(t *testing.T) {
	recorder := newRecordingTracer(t)
	uncompressed := bytes.Repeat([]byte("a"), 1024)

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write(uncompressed)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(fiber.MethodPost, "/echo", bytes.NewReader(compressed.Bytes()))
	req.Header.Set(fiber.HeaderContentEncoding, "gzip")
	spans := runBodyTestRequest(t, recorder, req, func(c *fiber.Ctx) error {
		return c.SendString("ok")
	})

	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])
	require.Contains(t, attrs, semconv.HTTPRequestBodySizeKey)
	got := attrs[semconv.HTTPRequestBodySizeKey].AsInt64()
	assert.Equal(t, int64(compressed.Len()), got)
	assert.NotEqual(t, int64(len(uncompressed)), got)
	assert.Equal(t, int64(len("ok")), attrs[semconv.HTTPResponseBodySizeKey].AsInt64())
}

func TestResponseBodySizeOmittedWithoutResponseBody(t *testing.T) {
	tests := []struct {
		name   string
		method string
		path   string
		handle func(*fiber.Ctx) error
	}{
		{
			name:   "HEAD",
			method: fiber.MethodHead,
			path:   "/head",
			handle: func(c *fiber.Ctx) error { return c.SendString("payload") },
		},
		{
			name:   "102",
			method: fiber.MethodGet,
			path:   "/processing",
			handle: func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusProcessing) },
		},
		{
			name:   "204",
			method: fiber.MethodGet,
			path:   "/no-content",
			handle: func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusNoContent) },
		},
		{
			name:   "304",
			method: fiber.MethodGet,
			path:   "/not-modified",
			handle: func(c *fiber.Ctx) error { return c.SendStatus(fiber.StatusNotModified) },
		},
		{
			name:   "handler error",
			method: fiber.MethodGet,
			path:   "/fail",
			handle: func(c *fiber.Ctx) error {
				if err := c.SendString("partial"); err != nil {
					return err
				}
				return errors.New("handler failed")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)
			req := httptest.NewRequest(tt.method, tt.path, nil)
			spans := runBodyTestRequest(t, recorder, req, tt.handle)

			require.Len(t, spans, 1)
			attrs := attrsOf(t, spans[0])
			assert.NotContains(t, attrs, semconv.HTTPResponseBodySizeKey)
		})
	}
}

// A middleware may rewrite an incoming HEAD to GET via c.Method before
// routing. fasthttp still suppresses the wire body because RequestHeader still
// carries "HEAD", so the hook must judge HEAD from fasthttp's request header
// rather than from Fiber's mutable c.Method().
func TestResponseBodySizeOmittedWhenHeadRewrittenToGet(t *testing.T) {
	recorder := newRecordingTracer(t)

	var bodyLenAfterNext int
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)

		require.Equal(t, fiber.MethodGet, c.Method(fiber.MethodGet))
		err := nextFrame(app, c, true, c.Next)
		AfterNext(ictx, true, err)
		bodyLenAfterNext = len(c.Response().Body())
		return err
	})
	app.Get("/rewritten", func(c *fiber.Ctx) error {
		return c.SendString("payload")
	})

	req := httptest.NewRequest(fiber.MethodHead, "/rewritten", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	require.Positive(t, bodyLenAfterNext, "the handler must have set a response body")
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])
	assert.NotContains(t, attrs, semconv.HTTPResponseBodySizeKey)
}

// Fiber allows registering lowercase "head" in Config.RequestMethods, and
// app.Use attaches global middleware to that method stack. fasthttp only
// suppresses the wire body when RequestHeader.IsHead() matches exact "HEAD",
// so a lowercase "head" response that writes a body actually sends it on the
// wire and must record http.response.body.size.
func TestResponseBodySizeRecordedForLowercaseHeadMethod(t *testing.T) {
	recorder := newRecordingTracer(t)
	const payload = "payload"
	lowercaseHead := strings.ToLower(fiber.MethodHead)

	app := fiber.New(fiber.Config{
		RequestMethods: []string{lowercaseHead},
	})
	app.Use(func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := nextFrame(app, c, true, c.Next)
		AfterNext(ictx, true, err)
		return err
	})
	app.Use(func(c *fiber.Ctx) error {
		return c.SendString(payload)
	})

	req := httptest.NewRequest(lowercaseHead, "/head", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusOK, resp.StatusCode)
	require.Equal(t, payload, string(body), "fasthttp must send the wire body for lowercase head")

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	attrs := attrsOf(t, spans[0])
	require.Contains(t, attrs, semconv.HTTPResponseBodySizeKey)
	assert.Equal(t, int64(len(payload)), attrs[semconv.HTTPResponseBodySizeKey].AsInt64())
}

func TestResponseStreamIsNeverDrainedByBodySize(t *testing.T) {
	const payload = "streamed response"
	tests := []struct {
		name         string
		size         []int
		wantRecorded bool
	}{
		{name: "known stream size", size: []int{len(payload)}, wantRecorded: true},
		{name: "unknown stream size", wantRecorded: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)
			reader := &countingReader{reader: bytes.NewReader([]byte(payload))}
			var readAtAfterNext int64

			app := fiber.New()
			app.Post("/stream", func(c *fiber.Ctx) error {
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				err := c.SendStream(reader, tt.size...)
				AfterNext(ictx, true, err)
				readAtAfterNext = reader.bytesRead
				return err
			})

			req := httptest.NewRequest(fiber.MethodPost, "/stream", nil)
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			assert.Zero(t, readAtAfterNext, "stream must not be read before AfterNext returns")
			attrs := attrsOf(t, spans[0])
			if tt.wantRecorded {
				require.Contains(t, attrs, semconv.HTTPResponseBodySizeKey)
				assert.Equal(t, int64(len(payload)), attrs[semconv.HTTPResponseBodySizeKey].AsInt64())
			} else {
				assert.NotContains(t, attrs, semconv.HTTPResponseBodySizeKey)
			}
		})
	}
}

func TestRequestBodySizeIsStreamSafeAndCapturedBeforeHandler(t *testing.T) {
	const payload = "request stream"
	tests := []struct {
		name         string
		size         int
		wantRecorded bool
	}{
		{name: "known stream size", size: len(payload), wantRecorded: true},
		{name: "unknown stream size", size: -1, wantRecorded: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)
			reader := &countingReader{reader: bytes.NewReader([]byte(payload))}
			var readAtAfterNext int64

			app := fiber.New()
			app.Post("/upload", func(c *fiber.Ctx) error {
				c.Request().SetBodyStream(reader, tt.size)
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				err := c.SendString("ok")
				AfterNext(ictx, true, err)
				readAtAfterNext = reader.bytesRead
				return err
			})

			req := httptest.NewRequest(fiber.MethodPost, "/upload", nil)
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			assert.Zero(t, readAtAfterNext, "request stream must not be read")
			attrs := attrsOf(t, spans[0])
			if tt.wantRecorded {
				require.Contains(t, attrs, semconv.HTTPRequestBodySizeKey)
				assert.Equal(t, int64(len(payload)), attrs[semconv.HTTPRequestBodySizeKey].AsInt64())
			} else {
				assert.NotContains(t, attrs, semconv.HTTPRequestBodySizeKey)
			}
		})
	}

	t.Run("snapshot before handler mutation", func(t *testing.T) {
		recorder := newRecordingTracer(t)
		const original = "original"
		req := httptest.NewRequest(fiber.MethodPost, "/mutate", strings.NewReader(original))
		spans := runBodyTestRequest(t, recorder, req, func(c *fiber.Ctx) error {
			c.Request().SetBodyString("a much longer replacement body")
			return c.SendString("ok")
		})

		require.Len(t, spans, 1)
		attrs := attrsOf(t, spans[0])
		require.Contains(t, attrs, semconv.HTTPRequestBodySizeKey)
		assert.Equal(t, int64(len(original)), attrs[semconv.HTTPRequestBodySizeKey].AsInt64())
	})
}
