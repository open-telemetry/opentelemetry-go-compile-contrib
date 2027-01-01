// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

// newRecordingTracer installs a real SDK tracer so the hooks exercise the same
// code path they do in a build, and returns the recorder holding finished spans.
func newRecordingTracer(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	useTracer(t, tp.Tracer("test"))
	t.Cleanup(func() { require.NoError(t, tp.Shutdown(context.WithoutCancel(t.Context()))) })

	return recorder
}

// useTracer replaces the package-level tracer and propagator installed by
// initInstrumentation. initOnce is sync.Once-guarded and would otherwise
// replace them the first time a hook runs.
func useTracer(t *testing.T, tr trace.Tracer) {
	t.Helper()

	tracer = tr
	propagator = propagation.TraceContext{}
	initOnce.Do(func() {})
}

func attrsOf(t *testing.T, span sdktrace.ReadOnlySpan) map[attribute.Key]attribute.Value {
	t.Helper()

	got := make(map[attribute.Key]attribute.Value, len(span.Attributes()))
	for _, kv := range span.Attributes() {
		got[kv.Key] = kv.Value
	}
	return got
}

// runRequest drives one request through a Fiber app whose handlers invoke the
// hooks the way the injected trampoline does.
func runRequest(t *testing.T, recorder *tracetest.SpanRecorder, method, target string,
	register func(app *fiber.App),
) []sdktrace.ReadOnlySpan {
	t.Helper()

	app := fiber.New()
	register(app)

	req := httptest.NewRequest(method, target, nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	return recorder.Ended()
}

// nextFrame simulates the hook pair injected around the nested (*App).next
// call that (*Ctx).Next or (*Ctx).RestartRouting triggers. matched mirrors the
// bool that (*App).next returns to the trampoline.
func nextFrame(app *fiber.App, c *fiber.Ctx, matched bool, call func() error) error {
	ictx := hooktest.NewMockHookContext(app, c)
	BeforeNext(ictx, app, c)
	err := call()
	AfterNext(ictx, matched, err)
	return err
}

func TestBeforeAfterNextCreatesServerSpan(t *testing.T) {
	recorder := newRecordingTracer(t)

	var localsAfter any = "unset"
	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			// Stand in for the trampoline around (*App).next.
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			localsAfter = c.Locals(stateLocalKey)
			return err
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]

	assert.Equal(t, "GET /user/:id", span.Name())
	assert.Equal(t, trace.SpanKindServer, span.SpanKind())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.Empty(t, span.Events())

	attrs := attrsOf(t, span)
	assert.Equal(t, "GET", attrs["http.request.method"].AsString())
	assert.Equal(t, "/user/:id", attrs["http.route"].AsString())
	assert.Equal(t, "/user/42", attrs["url.path"].AsString())
	assert.Equal(t, "http", attrs["url.scheme"].AsString())
	assert.Equal(t, "example.com", attrs["server.address"].AsString())
	assert.Equal(t, int64(fiber.StatusOK), attrs["http.response.status_code"].AsInt64())
	assert.NotContains(t, attrs, attribute.Key("error.type"))
	assert.Nil(t, localsAfter, "per-request state must be removed from Locals")
}

// A route with more than one handler runs its chain inside a single
// (*App).next frame, so it must still produce exactly one span.
func TestRouteHandlerChainProducesExactlyOneSpan(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id",
			func(c *fiber.Ctx) error {
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				err := c.Next()
				AfterNext(ictx, true, err)
				return err
			},
			func(c *fiber.Ctx) error {
				return c.SendString("ok")
			},
		)
	})

	require.Len(t, spans, 1)
	assert.Equal(t, "GET /user/:id", spans[0].Name())
	assert.Equal(t, "/user/:id", attrsOf(t, spans[0])["http.route"].AsString())
}

func TestMiddlewareProducesExactlyOneSpan(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Use(func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			// (*Ctx).Next re-enters (*App).next for the route handler.
			err := nextFrame(app, c, true, c.Next)
			AfterNext(ictx, true, err)
			return err
		})
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			return c.SendString("ok")
		})
	})

	require.Len(t, spans, 1, "the outermost router frame owns the span")
	assert.Equal(t, "GET /user/:id", spans[0].Name())
	assert.Equal(t, "/user/:id", attrsOf(t, spans[0])["http.route"].AsString())
}

// Without middleware a router miss genuinely leaves c.route nil; the hooks are
// exercised through a test ErrorHandler that captures the real context and then
// delegates to fiber.DefaultErrorHandler.
func TestRouterErrorsWithoutMiddlewareOmitRoute(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		want   int
	}{
		{name: "404", method: fiber.MethodGet, target: "/missing", want: fiber.StatusNotFound},
		{name: "405", method: fiber.MethodPost, target: "/hello/world", want: fiber.StatusMethodNotAllowed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)
			defaultApp := fiber.New()

			routeHandlers := -1
			app := fiber.New(fiber.Config{
				ErrorHandler: func(c *fiber.Ctx, err error) error {
					// Fiber's fallback route carries the raw request path and no
					// handlers, proving c.route itself was nil.
					routeHandlers = len(c.Route().Handlers)
					ictx := hooktest.NewMockHookContext(defaultApp, c)
					BeforeNext(ictx, defaultApp, c)
					AfterNext(ictx, false, err)
					return fiber.DefaultErrorHandler(c, err)
				},
			})
			app.Get("/hello/:name", func(c *fiber.Ctx) error {
				return c.SendString("ok")
			})

			req := httptest.NewRequest(tt.method, tt.target, nil)
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			require.Equal(t, tt.want, resp.StatusCode)

			require.Zero(t, routeHandlers, "the test must exercise the real c.route == nil path")

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			span := spans[0]
			attrs := attrsOf(t, span)

			assert.Equal(t, tt.method, span.Name())
			assert.NotContains(t, attrs, attribute.Key("http.route"))
			assert.Equal(t, int64(tt.want), attrs["http.response.status_code"].AsInt64())
			assert.Equal(t, codes.Unset, span.Status().Code)
			assert.NotContains(t, attrs, attribute.Key("error.type"))
			assert.Empty(t, span.Events())
		})
	}
}

func TestMiddlewareUnmatchedRouteOmitsRoute(t *testing.T) {
	tests := []struct {
		name   string
		method string
		target string
		want   int
	}{
		{name: "404 through middleware", method: fiber.MethodGet, target: "/missing", want: fiber.StatusNotFound},
		{
			name:   "405 through middleware",
			method: fiber.MethodPost,
			target: "/hello/world",
			want:   fiber.StatusMethodNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			spans := runRequest(t, recorder, tt.method, tt.target, func(app *fiber.App) {
				app.Use(func(c *fiber.Ctx) error {
					ictx := hooktest.NewMockHookContext(app, c)
					BeforeNext(ictx, app, c)
					// The nested next frame is the leaf and finds no route.
					err := nextFrame(app, c, false, c.Next)
					AfterNext(ictx, true, err)
					return err
				})
				app.Get("/hello/:name", func(c *fiber.Ctx) error {
					return c.SendString("ok")
				})
			})

			require.Len(t, spans, 1)
			span := spans[0]
			attrs := attrsOf(t, span)

			assert.Equal(t, tt.method, span.Name(), "the middleware prefix must not become the span name")
			assert.NotContains(t, attrs, attribute.Key("http.route"))
			assert.Equal(t, int64(tt.want), attrs["http.response.status_code"].AsInt64())
			assert.Equal(t, codes.Unset, span.Status().Code)
			assert.NotContains(t, attrs, attribute.Key("error.type"))
			assert.Empty(t, span.Events())
		})
	}
}

func TestNestedMiddlewareUnmatchedRouteOmitsRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/missing", func(app *fiber.App) {
		app.Use(func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := nextFrame(app, c, true, c.Next)
			AfterNext(ictx, true, err)
			return err
		})
		app.Use(func(c *fiber.Ctx) error {
			return nextFrame(app, c, false, c.Next)
		})
		app.Get("/hello/:name", func(c *fiber.Ctx) error {
			return c.SendString("ok")
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET", span.Name())
	assert.NotContains(t, attrs, attribute.Key("http.route"))
	assert.Equal(t, int64(fiber.StatusNotFound), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.Empty(t, span.Events())
}

func TestMiddlewareSwallowingNotFoundOmitsRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	var respStatus int
	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := nextFrame(app, c, false, c.Next)
		if err != nil {
			err = c.SendStatus(fiber.StatusNotFound)
		}
		AfterNext(ictx, true, err)
		return err
	})
	app.Get("/hello/:name", func(c *fiber.Ctx) error {
		return c.SendString("ok")
	})

	req := httptest.NewRequest(fiber.MethodGet, "/missing", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	respStatus = resp.StatusCode
	require.Equal(t, fiber.StatusNotFound, respStatus)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET", span.Name())
	assert.NotContains(t, attrs, attribute.Key("http.route"))
	assert.Equal(t, int64(fiber.StatusNotFound), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.NotContains(t, attrs, attribute.Key("error.type"))
	assert.Empty(t, span.Events())
}

func TestPrefixMiddlewareShortCircuitRecordsPrefixRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/api/secret", func(app *fiber.App) {
		app.Use("/api", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendStatus(fiber.StatusUnauthorized)
			AfterNext(ictx, true, nil)
			return err
		})
		app.Get("/api/secret", func(c *fiber.Ctx) error {
			return c.SendString("secret")
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET /api", span.Name())
	assert.Equal(t, "/api", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusUnauthorized), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.NotContains(t, attrs, attribute.Key("error.type"))
	assert.Empty(t, span.Events())
}

func TestMatchedHandlerFiberErrorKeepsRouteAndUnsetStatus(t *testing.T) {
	recorder := newRecordingTracer(t)
	notFound := fiber.NewError(fiber.StatusNotFound, "nope")

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			AfterNext(ictx, true, notFound)
			return notFound
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)

	assert.Equal(t, "GET /user/:id", span.Name())
	assert.Equal(t, "/user/:id", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusNotFound), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Unset, span.Status().Code)
	assert.NotContains(t, attrs, attribute.Key("error.type"))
	assert.Empty(t, span.Events(), "4xx responses must not record an exception event")
}

func TestRestartRoutingRecordsFallbackRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/old", func(app *fiber.App) {
		app.Use(func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)

			// The first nested next finds no route; after the path is
			// rewritten, RestartRouting re-enters (*App).next and matches the
			// fallback route. A matched route returns a nil error, so err == nil
			// stands in for the trampoline's matched bool.
			inner := hooktest.NewMockHookContext(app, c)
			BeforeNext(inner, app, c)
			err := c.Next()
			AfterNext(inner, err == nil, err)
			if err != nil {
				c.Path("/fallback")
				restart := hooktest.NewMockHookContext(app, c)
				BeforeNext(restart, app, c)
				err = c.RestartRouting()
				AfterNext(restart, err == nil, err)
			}

			AfterNext(ictx, true, err)
			return err
		})
		app.Get("/fallback", func(c *fiber.Ctx) error {
			return c.SendString("fallback")
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET /fallback", span.Name())
	assert.Equal(t, "/fallback", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusOK), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Unset, span.Status().Code)
}

func TestRecoverMiddlewareClosesSpanAndCleansState(t *testing.T) {
	recorder := newRecordingTracer(t)

	var localsAfter any = "unset"
	spans := runRequest(t, recorder, fiber.MethodGet, "/panic", func(app *fiber.App) {
		app.Use(func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)

			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fiber.NewError(fiber.StatusInternalServerError, "recovered")
					}
				}()
				// Mirror the otelc trampoline around the nested (*App).next:
				// its deferred AfterNext still runs as the panic unwinds, with
				// zero-valued return slots (false, nil).
				inner := hooktest.NewMockHookContext(app, c)
				var (
					innerMatched bool
					innerErr     error
				)
				BeforeNext(inner, app, c)
				defer func() {
					AfterNext(inner, innerMatched, innerErr)
				}()
				innerErr = c.Next()
				innerMatched = innerErr == nil
				err = innerErr
			}()

			AfterNext(ictx, true, err)
			localsAfter = c.Locals(stateLocalKey)
			return err
		})
		app.Get("/panic", func(_ *fiber.Ctx) error {
			panic("boom")
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET /panic", span.Name(), "a recovered route panic must keep its matched route")
	assert.Equal(t, "/panic", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusInternalServerError), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "500", attrs["error.type"].AsString())
	assert.Equal(t, codes.Error, span.Status().Code)
	require.Len(t, span.Events(), 1, "the recovered error must be recorded")
	assert.Nil(t, localsAfter, "request state must be cleared from Locals")
}

func TestRecoverMiddlewareAfterUnmatchedRoutePanicOmitsRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	spans := runRequest(t, recorder, fiber.MethodGet, "/missing", func(app *fiber.App) {
		app.Use(func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)

			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fiber.NewError(fiber.StatusInternalServerError, "recovered")
					}
				}()
				inner := hooktest.NewMockHookContext(app, c)
				var (
					innerMatched bool
					innerErr     error
				)
				BeforeNext(inner, app, c)
				defer func() {
					AfterNext(inner, innerMatched, innerErr)
				}()
				innerErr = c.Next()
				innerMatched = innerErr == nil
				err = innerErr
			}()

			AfterNext(ictx, true, err)
			return err
		})
		app.Use(func(c *fiber.Ctx) error {
			err := nextFrame(app, c, false, c.Next)
			if err != nil {
				panic("post-404 middleware panic")
			}
			return nil
		})
		app.Get("/hello/:name", func(c *fiber.Ctx) error {
			return c.SendString("ok")
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET", span.Name(), "panicking after an unmatched child frame must not leak a middleware route")
	assert.NotContains(t, attrs, attribute.Key("http.route"))
	assert.Equal(t, int64(fiber.StatusInternalServerError), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "500", attrs["error.type"].AsString())
	assert.Equal(t, codes.Error, span.Status().Code)
	require.Len(t, span.Events(), 1)
}

func TestRestartRoutingRematchSameRoutePanicKeepsRoute(t *testing.T) {
	recorder := newRecordingTracer(t)

	var localsAfter any = "unset"
	spans := runRequest(t, recorder, fiber.MethodGet, "/self", func(app *fiber.App) {
		app.Get("/self", func(c *fiber.Ctx) error {
			if c.Locals("restarted") != nil {
				panic("restarted boom")
			}
			c.Locals("restarted", true)

			outer := hooktest.NewMockHookContext(app, c)
			BeforeNext(outer, app, c)

			var err error
			func() {
				defer func() {
					if r := recover(); r != nil {
						err = fiber.NewError(fiber.StatusInternalServerError, "recovered")
					}
				}()
				// Mirror the otelc trampoline around RestartRouting's nested
				// (*App).next call, which re-matches the exact same *fiber.Route
				// pointer and panics before returning.
				restart := hooktest.NewMockHookContext(app, c)
				var (
					restartMatched bool
					restartErr     error
				)
				BeforeNext(restart, app, c)
				defer func() {
					AfterNext(restart, restartMatched, restartErr)
				}()
				restartErr = c.RestartRouting()
				restartMatched = restartErr == nil
				err = restartErr
			}()

			AfterNext(outer, true, err)
			localsAfter = c.Locals(stateLocalKey)
			return err
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)
	assert.Equal(t, "GET /self", span.Name(), "re-matching the same route before panic must keep its route")
	assert.Equal(t, "/self", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusInternalServerError), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "500", attrs["error.type"].AsString())
	assert.Equal(t, codes.Error, span.Status().Code)
	require.Len(t, span.Events(), 1, "the recovered panic error must be recorded")
	assert.Nil(t, localsAfter, "request state must be cleared from Locals")
}

func TestHandlerErrorIsRecordedAsFiveHundred(t *testing.T) {
	recorder := newRecordingTracer(t)
	handlerErr := errors.New("boom")

	spans := runRequest(t, recorder, fiber.MethodGet, "/fail", func(app *fiber.App) {
		app.Get("/fail", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			AfterNext(ictx, true, handlerErr)
			return handlerErr
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)

	assert.Equal(t, "GET /fail", span.Name())
	assert.Equal(t, "/fail", attrs["http.route"].AsString())
	assert.Equal(t, codes.Error, span.Status().Code)
	assert.Equal(t, "boom", span.Status().Description)
	// The response still reads 200 at this point: Fiber runs its error handler
	// only after (*App).next returns, so the status has to come from the error.
	assert.Equal(t, int64(fiber.StatusInternalServerError), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "500", attrs["error.type"].AsString())
	require.Len(t, span.Events(), 1, "the error must be recorded on the span")
}

func TestExplicitServerErrorSetsErrorTypeWithoutEvent(t *testing.T) {
	recorder := newRecordingTracer(t)

	// The handler answers 503 itself and returns no error.
	spans := runRequest(t, recorder, fiber.MethodGet, "/busy", func(app *fiber.App) {
		app.Get("/busy", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendStatus(fiber.StatusServiceUnavailable)
			AfterNext(ictx, true, nil)
			return err
		})
	})

	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)

	assert.Equal(t, "GET /busy", span.Name())
	assert.Equal(t, "/busy", attrs["http.route"].AsString())
	assert.Equal(t, int64(fiber.StatusServiceUnavailable), attrs["http.response.status_code"].AsInt64())
	assert.Equal(t, "503", attrs["error.type"].AsString())
	assert.Equal(t, codes.Error, span.Status().Code)
	assert.Empty(t, span.Events(), "an explicit status has no Go error to record")
}

func TestCustomErrorHandlerLeavesStatusUnrecorded(t *testing.T) {
	recorder := newRecordingTracer(t)
	handlerErr := errors.New("boom")

	// This app maps every error to 400, not the 500 fiber.DefaultErrorHandler
	// would write. The handler runs after (*App).next returns, so the hook
	// cannot see the result and must not guess.
	app := fiber.New(fiber.Config{
		ErrorHandler: func(c *fiber.Ctx, _ error) error {
			return c.SendStatus(fiber.StatusBadRequest)
		},
	})
	app.Get("/fail", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		AfterNext(ictx, true, handlerErr)
		return handlerErr
	})

	req := httptest.NewRequest(fiber.MethodGet, "/fail", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusBadRequest, resp.StatusCode)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)

	_, recorded := attrs["http.response.status_code"]
	assert.False(t, recorded,
		"a guessed status is worse than none when Config.ErrorHandler can remap it")

	// The handler still failed, so the span says so without claiming a code,
	// and error.type falls back to the type of the error.
	assert.Equal(t, codes.Error, span.Status().Code)
	assert.Equal(t, "*errors.errorString", attrs["error.type"].AsString())
	require.Len(t, span.Events(), 1, "the error must still be recorded")
}

// A mounted sub-app created with its own Config.ErrorHandler runs that handler
// for errors from its routes: fiber's (*App).ErrorHandler dispatches by
// request path to the sub-app. The sub-app's routes are cloned into the
// parent's stack, so the hooks only ever see the parent - which kept
// DefaultErrorHandler - and fiber exposes no public API to enumerate mounted
// apps. The status recorded for such requests therefore follows
// DefaultErrorHandler semantics and can disagree with the response actually
// written. This test pins that documented divergence; see
// usesDefaultErrorHandler.
func TestMountedSubAppErrorHandlerIsNotObservable(t *testing.T) {
	recorder := newRecordingTracer(t)
	handlerErr := errors.New("boom")

	parent := fiber.New()
	sub := fiber.New(fiber.Config{
		ErrorHandler: func(c *fiber.Ctx, _ error) error {
			return c.SendStatus(fiber.StatusBadRequest)
		},
	})
	sub.Get("/fail", func(c *fiber.Ctx) error {
		// The parent's (*App).next frame drives this cloned route, so the
		// trampoline would pass the parent app.
		ictx := hooktest.NewMockHookContext(parent, c)
		BeforeNext(ictx, parent, c)
		AfterNext(ictx, true, handlerErr)
		return handlerErr
	})
	parent.Mount("/sub", sub)

	req := httptest.NewRequest(fiber.MethodGet, "/sub/fail", nil)
	resp, err := parent.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	// The sub-app's handler remapped the error to 400...
	require.Equal(t, fiber.StatusBadRequest, resp.StatusCode,
		"fiber must dispatch to the mounted sub-app's ErrorHandler")

	// ...while the hook, seeing only the parent, recorded the 500 that
	// DefaultErrorHandler would have written.
	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, int64(fiber.StatusInternalServerError),
		attrsOf(t, spans[0])["http.response.status_code"].AsInt64())
	assert.Equal(t, codes.Error, spans[0].Status().Code)
	require.Len(t, spans[0].Events(), 1, "the error must still be recorded")
}

func TestMiddlewareMethodRewriteKeepsInitialMethod(t *testing.T) {
	recorder := newRecordingTracer(t)

	app := fiber.New()
	app.Use(func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)

		// The middleware rewrites the request method before routing; the
		// server span must still describe the method observed on entry.
		require.Equal(t, fiber.MethodPost, c.Method(fiber.MethodPost))
		err := nextFrame(app, c, true, c.Next)
		AfterNext(ictx, true, err)
		return err
	})
	app.Post("/rewritten", func(c *fiber.Ctx) error {
		return c.SendString("ok")
	})

	req := httptest.NewRequest(fiber.MethodGet, "/rewritten", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, fiber.StatusOK, resp.StatusCode)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	span := spans[0]
	attrs := attrsOf(t, span)

	assert.Equal(t, "GET /rewritten", span.Name())
	assert.Equal(t, "GET", attrs["http.request.method"].AsString())
	assert.Equal(t, "/rewritten", attrs["http.route"].AsString())
	assert.Equal(t, codes.Unset, span.Status().Code)
}

func TestDisabledInstrumentationCreatesNoSpan(t *testing.T) {
	recorder := newRecordingTracer(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", instrumentationKey)

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			return err
		})
	})

	assert.Empty(t, spans)
}

func TestEnabledInstrumentationCreatesSpan(t *testing.T) {
	recorder := newRecordingTracer(t)
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", instrumentationKey)

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			return err
		})
	})

	require.Len(t, spans, 1)
}

func TestHooksIgnoreNilAndZeroInputs(t *testing.T) {
	recorder := newRecordingTracer(t)
	app := fiber.New()

	BeforeNext(nil, app, nil)
	BeforeNext(hooktest.NewMockHookContext(), app, nil)
	BeforeNext(hooktest.NewMockHookContext(), app, &fiber.Ctx{})
	AfterNext(nil, true, nil)

	junk := hooktest.NewMockHookContext(app)
	junk.SetData("not a frame")
	AfterNext(junk, true, nil)
	AfterNext(hooktest.NewMockHookContext(app), true, nil)

	span := &nonRecordingSpan{}
	outerZeroCtx := hooktest.NewMockHookContext(app, &fiber.Ctx{})
	outerZeroCtx.SetData(&hookData{
		state:       &requestState{},
		isOutermost: true,
		span:        span,
		reqMethod:   fiber.MethodGet,
	})
	AfterNext(outerZeroCtx, true, nil)
	assert.True(t, span.ended, "AfterNext must still end the span when c.Context() is nil")

	assert.Empty(t, recorder.Ended())
}

func TestSpanIsVisibleToTheHandler(t *testing.T) {
	recorder := newRecordingTracer(t)
	var seen trace.SpanContext

	spans := runRequest(t, recorder, fiber.MethodGet, "/user/42", func(app *fiber.App) {
		app.Get("/user/:id", func(c *fiber.Ctx) error {
			ictx := hooktest.NewMockHookContext(app, c)
			BeforeNext(ictx, app, c)
			// Anything the handler calls must nest under the server span.
			seen = trace.SpanContextFromContext(c.UserContext())
			err := c.SendString("ok")
			AfterNext(ictx, true, nil)
			return err
		})
	})

	require.Len(t, spans, 1)
	assert.True(t, seen.IsValid(), "handler must see a recording span on the user context")
	assert.Equal(t, spans[0].SpanContext().SpanID(), seen.SpanID())
}

func TestIncomingTraceContextIsContinued(t *testing.T) {
	recorder := newRecordingTracer(t)
	otel.SetTextMapPropagator(propagation.TraceContext{})

	const (
		traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID  = "0102030405060708"
	)

	app := fiber.New()
	app.Get("/user/:id", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)
		return err
	})

	req := httptest.NewRequest(fiber.MethodGet, "/user/42", nil)
	req.Header.Set("Traceparent", "00-"+traceID+"-"+spanID+"-01")
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	assert.Equal(t, traceID, spans[0].SpanContext().TraceID().String(),
		"the span must join the caller's trace")
	assert.Equal(t, spanID, spans[0].Parent().SpanID().String())
}

func TestHeaderCarrierReadsRequestHeaders(t *testing.T) {
	app := fiber.New()

	var keys []string
	var got string
	var missing string
	app.Get("/", func(c *fiber.Ctx) error {
		carrier := headerCarrier{c: c}
		got = carrier.Get("X-Probe")
		missing = carrier.Get("X-Missing")
		// Overwrite the underlying pooled header buffer in place; the string
		// returned by Get must be an independent copy.
		raw := c.Request().Header.Peek("X-Probe")
		require.NotEmpty(t, raw)
		for i := range raw {
			raw[i] = 'x'
		}
		keys = carrier.Keys()
		carrier.Set("X-Set", "written")
		assert.Equal(t, "written", c.Get("X-Set"))
		return c.SendString("ok")
	})

	req := httptest.NewRequest(fiber.MethodGet, "/", nil)
	req.Header.Set("X-Probe", "value")
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, "value", got)
	assert.Empty(t, missing)
	assert.Contains(t, keys, "X-Probe")
}

// trace.ParseTraceState retains substrings of the tracestate header inside the
// recorded SpanContext. Overwriting fasthttp's pooled header bytes in place
// right after AfterNext deterministically catches any zero-copy alias returned
// by headerCarrier.Get.
func TestPooledTraceStateSurvivesBufferOverwrite(t *testing.T) {
	recorder := newRecordingTracer(t)

	const (
		traceID    = "4bf92f3577b34da6a3ce929d0e0e4736"
		spanID     = "0102030405060708"
		traceState = "vendor=opaque,service=checkout"
	)

	app := fiber.New()
	app.Get("/user/:id", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)

		raw := c.Request().Header.Peek("tracestate")
		require.NotEmpty(t, raw)
		for i := range raw {
			raw[i] = 'x'
		}
		return err
	})

	req := httptest.NewRequest(fiber.MethodGet, "/user/42", nil)
	req.Header.Set("Traceparent", "00-"+traceID+"-"+spanID+"-01")
	req.Header.Set("Tracestate", traceState)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	ts := spans[0].SpanContext().TraceState()
	assert.Equal(t, "opaque", ts.Get("vendor"))
	assert.Equal(t, "checkout", ts.Get("service"))
	assert.Equal(t, traceState, ts.String())
}

// server.address holds the host alone and server.port the port, so a Host
// header that carries a port has to be split between the two.
func TestServerAddressAndPortComeFromHostHeader(t *testing.T) {
	tests := []struct {
		name     string
		host     string
		wantAddr string
		wantPort int64 // 0 means server.port is absent
	}{
		{name: "name without port", host: "example.com", wantAddr: "example.com"},
		{name: "name with port", host: "localhost:3000", wantAddr: "localhost", wantPort: 3000},
		{name: "IPv4 with port", host: "127.0.0.1:8080", wantAddr: "127.0.0.1", wantPort: 8080},
		{name: "IPv6 with port", host: "[::1]:8443", wantAddr: "::1", wantPort: 8443},
		{name: "IPv6 without port", host: "[::1]", wantAddr: "::1"},
		{name: "empty port", host: "example.com:", wantAddr: "example.com"},
		{name: "port out of range", host: "example.com:70000", wantAddr: "example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := newRecordingTracer(t)

			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				ictx := hooktest.NewMockHookContext(app, c)
				BeforeNext(ictx, app, c)
				err := c.SendString("ok")
				AfterNext(ictx, true, nil)
				return err
			})

			req := httptest.NewRequest(fiber.MethodGet, "/", nil)
			req.Host = tt.host
			resp, err := app.Test(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			attrs := attrsOf(t, spans[0])

			assert.Equal(t, tt.wantAddr, attrs["server.address"].AsString())
			if tt.wantPort == 0 {
				assert.NotContains(t, attrs, attribute.Key("server.port"))
			} else {
				assert.Equal(t, tt.wantPort, attrs["server.port"].AsInt64())
			}
		})
	}
}

func TestSplitHostPort(t *testing.T) {
	tests := []struct {
		hostport string
		wantHost string
		wantPort int
	}{
		{hostport: "example.com", wantHost: "example.com"},
		{hostport: "example.com:8080", wantHost: "example.com", wantPort: 8080},
		{hostport: "example.com:65535", wantHost: "example.com", wantPort: 65535},
		{hostport: "example.com:65536", wantHost: "example.com"},
		{hostport: "example.com:70000", wantHost: "example.com"},
		{hostport: "example.com:0", wantHost: "example.com"},
		{hostport: "example.com:-1", wantHost: "example.com"},
		{hostport: "example.com:abc", wantHost: "example.com"},
		{hostport: "[::1]:8443", wantHost: "::1", wantPort: 8443},
		{hostport: "[::1]", wantHost: "::1"},
		{hostport: "[bad", wantHost: "[bad"},
		{hostport: "bad]", wantHost: "bad]"},
		{hostport: "[", wantHost: "["},
		{hostport: "", wantHost: ""},
	}

	for _, tt := range tests {
		t.Run(tt.hostport, func(t *testing.T) {
			host, port := splitHostPort(tt.hostport)
			assert.Equal(t, tt.wantHost, host)
			assert.Equal(t, tt.wantPort, port)
		})
	}
}

// With Immutable left at its default (false), Fiber hands out strings that
// alias fasthttp's pooled buffers. Span attributes and trace state must
// survive the buffer being reused by later requests.
func TestPooledRequestStringsAreCopiedForRecordedSpans(t *testing.T) {
	recorder := newRecordingTracer(t)

	app := fiber.New()
	app.Get("/:name", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)
		return err
	})

	names := []string{"first-path", "second-path", "third-path"}
	for i, name := range names {
		req := httptest.NewRequest(fiber.MethodGet, "/"+name+"?q="+name, nil)
		req.Host = "host-" + name + ".example.com"
		req.Header.Set("User-Agent", "agent-"+name)
		req.Header.Set("Traceparent", fmt.Sprintf("00-%032x-%016x-01", i+1, i+1))
		req.Header.Set("Tracestate", "vendor=req-"+name)
		resp, err := app.Test(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	spans := recorder.Ended()
	require.Len(t, spans, len(names))
	for i, span := range spans {
		attrs := attrsOf(t, span)
		name := names[i]
		assert.Equal(t, "/"+name, attrs["url.path"].AsString())
		assert.Equal(t, "q="+name, attrs["url.query"].AsString())
		assert.Equal(t, "host-"+name+".example.com", attrs["server.address"].AsString())
		assert.Equal(t, "agent-"+name, attrs["user_agent.original"].AsString())
		assert.Equal(t, "req-"+name, span.SpanContext().TraceState().Get("vendor"))
	}
}

func TestConcurrentRequestsKeepRecordedAttributesIntact(t *testing.T) {
	recorder := newRecordingTracer(t)

	app := fiber.New()
	app.Get("/:name", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)
		return err
	})

	const (
		rounds  = 4
		workers = 8
		total   = rounds * workers
	)

	var wg sync.WaitGroup
	errCh := make(chan error, total)
	for round := range rounds {
		for worker := range workers {
			wg.Go(func() {
				name := fmt.Sprintf("path-%d-%d", round, worker)
				req := httptest.NewRequest(fiber.MethodGet, "/"+name, nil)
				req.Header.Set("User-Agent", "agent-"+name)
				resp, err := app.Test(req)
				if err != nil {
					errCh <- err
					return
				}
				_ = resp.Body.Close()
			})
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		require.NoError(t, err)
	}

	spans := recorder.Ended()
	require.Len(t, spans, total)
	seen := make(map[string]int, total)
	for _, span := range spans {
		attrs := attrsOf(t, span)
		path := attrs["url.path"].AsString()
		seen[path]++
		name := strings.TrimPrefix(path, "/")
		assert.Equal(t, "agent-"+name, attrs["user_agent.original"].AsString(), "span %q", path)
	}
	for round := range rounds {
		for worker := range workers {
			name := fmt.Sprintf("path-%d-%d", round, worker)
			assert.Equal(t, 1, seen["/"+name], "span for %q must be intact", name)
		}
	}
}

// nonRecordingSpan reports IsRecording=false but still observes End, so the
// test can prove the hook ends spans the SDK will not export.
type nonRecordingSpan struct {
	trace.Span
	ended bool
}

func (s *nonRecordingSpan) IsRecording() bool          { return false }
func (s *nonRecordingSpan) End(...trace.SpanEndOption) { s.ended = true }

// staticTracer embeds a real tracer only to satisfy the unexported method on
// the trace.Tracer interface, and overrides Start to return the stub span.
type staticTracer struct {
	trace.Tracer
	span trace.Span
}

func (s staticTracer) Start(
	ctx context.Context, _ string, _ ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	return ctx, s.span
}

func TestNonRecordingSpanStillEndsAndCleansLocals(t *testing.T) {
	span := &nonRecordingSpan{}
	useTracer(t, staticTracer{Tracer: noop.NewTracerProvider().Tracer("noop"), span: span})

	var localsAfter any = "unset"
	app := fiber.New()
	app.Get("/user/:id", func(c *fiber.Ctx) error {
		ictx := hooktest.NewMockHookContext(app, c)
		BeforeNext(ictx, app, c)
		err := c.SendString("ok")
		AfterNext(ictx, true, nil)
		localsAfter = c.Locals(stateLocalKey)
		return err
	})

	req := httptest.NewRequest(fiber.MethodGet, "/user/42", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.True(t, span.ended, "AfterNext must end the span even when it is not recording")
	assert.Nil(t, localsAfter, "request state must be removed from Locals")
}

func TestInitInstrumentationUsesGlobalProviders(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	prevTracer := tracer
	prevHookProp := propagator

	recorder := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	prop := propagation.TraceContext{}

	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
		tracer = prevTracer
		propagator = prevHookProp
		if prevTracer == nil {
			initOnce = sync.Once{}
		}
		require.NoError(t, tp.Shutdown(context.WithoutCancel(t.Context())))
	})

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(prop)
	tracer = nil
	propagator = nil
	initOnce = sync.Once{}

	initInstrumentation()

	require.NotNil(t, tracer)
	assert.Equal(t, prop, propagator)

	_, span := tracer.Start(t.Context(), "probe")
	span.End()
	require.Len(t, recorder.Ended(), 1)
	assert.Equal(t, instrumentationName, recorder.Ended()[0].InstrumentationScope().Name)
}

func TestUsesDefaultErrorHandler(t *testing.T) {
	assert.False(t, usesDefaultErrorHandler(nil))
	assert.True(t, usesDefaultErrorHandler(&fiber.App{}))
	assert.True(t, usesDefaultErrorHandler(fiber.New()))
	assert.False(t, usesDefaultErrorHandler(fiber.New(fiber.Config{
		ErrorHandler: func(c *fiber.Ctx, _ error) error {
			return c.SendStatus(fiber.StatusBadRequest)
		},
	})))
}

func TestMatchedRouteFiltersFallbackRoute(t *testing.T) {
	assert.Empty(t, matchedRoute(nil, true))
	assert.Empty(t, matchedRoute(&fiber.Ctx{}, true))

	var got string
	app := fiber.New(fiber.Config{
		ErrorHandler: func(c *fiber.Ctx, err error) error {
			got = matchedRoute(c, true)
			return fiber.DefaultErrorHandler(c, err)
		},
	})

	req := httptest.NewRequest(fiber.MethodGet, "/missing", nil)
	resp, err := app.Test(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Empty(t, got, "Fiber's handlerless fallback route must be filtered out")
}

func TestCloneMethod(t *testing.T) {
	methods := []string{
		fiber.MethodConnect,
		fiber.MethodDelete,
		fiber.MethodGet,
		fiber.MethodHead,
		fiber.MethodOptions,
		fiber.MethodPatch,
		fiber.MethodPost,
		fiber.MethodPut,
		fiber.MethodTrace,
		"PURGE",
	}
	for _, method := range methods {
		assert.Equal(t, method, cloneMethod(method))
	}
}

func TestCloneScheme(t *testing.T) {
	for _, scheme := range []string{schemeHTTP, schemeHTTPS, "ws"} {
		assert.Equal(t, scheme, cloneScheme(scheme))
	}
}
