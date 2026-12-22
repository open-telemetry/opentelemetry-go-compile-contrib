// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gorilla/mux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"
)

func setupContextTracer(t *testing.T) (*tracetest.SpanRecorder, trace.Tracer) {
	t.Helper()
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
	})
	return sr, tp.Tracer("test")
}

func newRequestWithSpan(method, target string, span trace.Span) *http.Request {
	ctx := context.Background()
	if span != nil {
		ctx = trace.ContextWithSpan(ctx, span)
	}
	return httptest.NewRequest(method, target, nil).WithContext(ctx)
}

func runHookedMatch(r *mux.Router, req *http.Request, match *mux.RouteMatch) bool {
	ictx := hooktest.NewMockHookContext(r, req, match)
	BeforeMatch(ictx, r, req, match)
	matched := r.Match(req, match)
	AfterMatch(ictx, matched)
	return matched
}

func spanAttrsMap(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := make(map[string]any, len(span.Attributes()))
	for _, a := range span.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	return attrs
}

func TestMatch_UpdatesSpanNameAndRoute(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	r := mux.NewRouter()
	r.HandleFunc("/users/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)

	req := newRequestWithSpan(http.MethodGet, "/users/42", span)
	var match mux.RouteMatch
	matched := runHookedMatch(r, req, &match)

	require.True(t, matched)
	_, stillStored := activeMatches.Load(&match)
	assert.False(t, stillStored, "root AfterMatch must clean up activeMatches entry")

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET /users/{id}", ended.Name())
	assert.Equal(t, "/users/{id}", spanAttrsMap(ended)["http.route"])
}

func TestMatch_SubrouterMatched(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodPost)

	root := mux.NewRouter()
	sub := root.PathPrefix("/api/v1").Subrouter()
	innerRoute := sub.HandleFunc("/items/{id:[0-9]+}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}).Methods(http.MethodPost)

	req := newRequestWithSpan(http.MethodPost, "/api/v1/items/99", span)
	var match mux.RouteMatch

	rootCtx := hooktest.NewMockHookContext(root, req, &match)
	BeforeMatch(rootCtx, root, req, &match)

	subCtx := hooktest.NewMockHookContext(sub, req, &match)
	BeforeMatch(subCtx, sub, req, &match)
	match.Route = innerRoute
	AfterMatch(subCtx, true)

	AfterMatch(rootCtx, true)

	_, stillStored := activeMatches.Load(&match)
	assert.False(t, stillStored)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "POST /api/v1/items/{id:[0-9]+}", ended.Name())
	assert.Equal(t, "/api/v1/items/{id:[0-9]+}", spanAttrsMap(ended)["http.route"])
}

func TestMatch_SubrouterMatcherAfterSubrouterFails(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodPost)

	root := mux.NewRouter()
	prefixRoute := root.PathPrefix("/api")
	sub := prefixRoute.Subrouter()
	innerRoute := sub.HandleFunc("/items/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	prefixRoute.Methods(http.MethodGet)

	req := newRequestWithSpan(http.MethodPost, "/api/items/9", span)
	var match mux.RouteMatch

	// Simulate root Match entering subrouter Match (which matches innerRoute),
	// followed by the parent route's Methods(GET) matcher failing.
	rootCtx := hooktest.NewMockHookContext(root, req, &match)
	BeforeMatch(rootCtx, root, req, &match)

	subCtx := hooktest.NewMockHookContext(sub, req, &match)
	BeforeMatch(subCtx, sub, req, &match)
	match.Route = innerRoute
	AfterMatch(subCtx, true)

	// Subrouter AfterMatch must not have mutated the span prematurely.
	match.MatchErr = mux.ErrMethodMismatch
	AfterMatch(rootCtx, false)

	_, stillStored := activeMatches.Load(&match)
	assert.False(t, stillStored)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "POST", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute)
}

func TestMatch_UnmatchedAndCustomErrorHandlers(t *testing.T) {
	t.Run("root 404 not found", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		r := mux.NewRouter()
		r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {})

		req := newRequestWithSpan(http.MethodGet, "/missing", span)
		var match mux.RouteMatch
		matched := runHookedMatch(r, req, &match)

		assert.False(t, matched)
		_, stillStored := activeMatches.Load(&match)
		assert.False(t, stillStored)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})

	t.Run("root 405 method not allowed", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodDelete)

		r := mux.NewRouter()
		r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

		req := newRequestWithSpan(http.MethodDelete, "/users/42", span)
		var match mux.RouteMatch
		matched := runHookedMatch(r, req, &match)

		assert.False(t, matched)
		assert.Equal(t, mux.ErrMethodMismatch, match.MatchErr)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "DELETE", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})

	t.Run("subrouter custom NotFoundHandler does not set parent prefix as route", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		root := mux.NewRouter()
		sub := root.PathPrefix("/api/v1").Subrouter()
		sub.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		})
		sub.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {})

		req := newRequestWithSpan(http.MethodGet, "/api/v1/missing", span)
		var match mux.RouteMatch
		matched := runHookedMatch(root, req, &match)

		// gorilla/mux returns true with MatchErr=ErrNotFound and parent Route when
		// a subrouter defines a custom NotFoundHandler.
		assert.True(t, matched)
		require.ErrorIs(t, match.MatchErr, mux.ErrNotFound)
		assert.NotNil(t, match.Route)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})

	t.Run("subrouter custom MethodNotAllowedHandler does not set parent prefix as route", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodPost)

		root := mux.NewRouter()
		prefixRoute := root.PathPrefix("/api/v1")
		sub := prefixRoute.Subrouter()
		sub.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusMethodNotAllowed)
		})
		sub.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

		req := newRequestWithSpan(http.MethodPost, "/api/v1/users/42", span)
		var match mux.RouteMatch

		rootCtx := hooktest.NewMockHookContext(root, req, &match)
		BeforeMatch(rootCtx, root, req, &match)

		subCtx := hooktest.NewMockHookContext(sub, req, &match)
		BeforeMatch(subCtx, sub, req, &match)
		matched := sub.Match(req, &match)
		assert.True(t, matched)
		require.ErrorIs(t, match.MatchErr, mux.ErrMethodMismatch)
		AfterMatch(subCtx, matched)

		// Parent Route.Match clears ErrMethodMismatch and sets match.Route to prefixRoute.
		match.MatchErr = nil
		match.Route = prefixRoute
		AfterMatch(rootCtx, true)

		_, stillStored := activeMatches.Load(&match)
		assert.False(t, stillStored)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "POST", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})
}

func TestMatch_RouteWithoutPathTemplateIsNoop(t *testing.T) {
	t.Run("matcher-only route without path", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		r := mux.NewRouter()
		r.Methods(http.MethodGet).HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})

		req := newRequestWithSpan(http.MethodGet, "/anything", span)
		var match mux.RouteMatch
		matched := runHookedMatch(r, req, &match)

		require.True(t, matched)
		require.NotNil(t, match.Route)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})

	t.Run("empty path template route", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		r := mux.NewRouter()
		route := r.Path("").HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})

		req := newRequestWithSpan(http.MethodGet, "/", span)
		match := mux.RouteMatch{Route: route}
		ictx := hooktest.NewMockHookContext(r, req, &match)
		BeforeMatch(ictx, r, req, &match)
		AfterMatch(ictx, true)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})
}

func TestMatch_RealRouterServeHTTPFlow(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	r := mux.NewRouter()
	sub := r.PathPrefix("/api").Subrouter()
	sub.HandleFunc("/orders/{orderId}", func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, "ord-123", mux.Vars(req)["orderId"])
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)

	req := newRequestWithSpan(http.MethodGet, "/api/orders/ord-123", span)
	var match mux.RouteMatch
	require.True(t, runHookedMatch(r, req, &match))

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	span.End()
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET /api/orders/{orderId}", ended.Name())
	assert.Equal(t, "/api/orders/{orderId}", spanAttrsMap(ended)["http.route"])
}

func TestMatch_DisabledInstrumentationSkips(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "mux")
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	r := mux.NewRouter()
	r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

	req := newRequestWithSpan(http.MethodGet, "/users/42", span)
	var match mux.RouteMatch
	require.True(t, runHookedMatch(r, req, &match))

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute)
}

func TestMatch_MidFlightToggleUsesBeforeDecision(t *testing.T) {
	t.Run("disabled at BeforeMatch stays disabled at AfterMatch", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		r := mux.NewRouter()
		r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "mux")
		req := newRequestWithSpan(http.MethodGet, "/users/42", span)
		var match mux.RouteMatch
		ictx := hooktest.NewMockHookContext(r, req, &match)
		BeforeMatch(ictx, r, req, &match)

		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "")
		matched := r.Match(req, &match)
		require.True(t, matched)
		AfterMatch(ictx, matched)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET", sr.Ended()[0].Name())
		_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
		assert.False(t, hasRoute)
	})

	t.Run("enabled at BeforeMatch completes and cleans up if disabled mid-flight", func(t *testing.T) {
		sr, tr := setupContextTracer(t)
		_, span := tr.Start(context.Background(), http.MethodGet)

		r := mux.NewRouter()
		r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

		req := newRequestWithSpan(http.MethodGet, "/users/42", span)
		var match mux.RouteMatch
		ictx := hooktest.NewMockHookContext(r, req, &match)
		BeforeMatch(ictx, r, req, &match)

		t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "mux")
		matched := r.Match(req, &match)
		require.True(t, matched)
		AfterMatch(ictx, matched)

		_, stillStored := activeMatches.Load(&match)
		assert.False(t, stillStored)

		span.End()
		require.Len(t, sr.Ended(), 1)
		assert.Equal(t, "GET /users/{id}", sr.Ended()[0].Name())
		assert.Equal(t, "/users/{id}", spanAttrsMap(sr.Ended()[0])["http.route"])
	})
}

func TestMatch_EnabledAllowlist(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "mux")
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	r := mux.NewRouter()
	r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

	req := newRequestWithSpan(http.MethodGet, "/users/42", span)
	var match mux.RouteMatch
	require.True(t, runHookedMatch(r, req, &match))

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/{id}", sr.Ended()[0].Name())
	assert.Equal(t, "/users/{id}", spanAttrsMap(sr.Ended()[0])["http.route"])
}

func TestMatch_GuardsAndNonRecordingSpan(t *testing.T) {
	sr, _ := setupContextTracer(t)
	r := mux.NewRouter()
	r.HandleFunc("/users/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

	// Nil hook context.
	BeforeMatch(nil, r, nil, nil)
	AfterMatch(nil, true)

	// Nil request.
	var match mux.RouteMatch
	ictxNilReq := hooktest.NewMockHookContext(r, (*http.Request)(nil), &match)
	BeforeMatch(ictxNilReq, r, nil, &match)
	AfterMatch(ictxNilReq, true)

	// Nil RouteMatch.
	req := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	ictxNilMatch := hooktest.NewMockHookContext(r, req, (*mux.RouteMatch)(nil))
	BeforeMatch(ictxNilMatch, r, req, nil)
	AfterMatch(ictxNilMatch, true)

	// Non-recording span (no active span in context).
	require.True(t, runHookedMatch(r, req, &match))
	_, stillStored := activeMatches.Load(&match)
	assert.False(t, stillStored)

	assert.Empty(t, sr.Ended())
}

func TestMatch_ConcurrentRequests(t *testing.T) {
	sr, tr := setupContextTracer(t)
	r := mux.NewRouter()
	r.HandleFunc("/items/{id}", func(http.ResponseWriter, *http.Request) {}).Methods(http.MethodGet)

	const n = 32
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, span := tr.Start(context.Background(), http.MethodGet)
			defer span.End()

			req := newRequestWithSpan(http.MethodGet, "/items/7", span)
			var match mux.RouteMatch
			require.True(t, runHookedMatch(r, req, &match))
		})
	}
	wg.Wait()

	require.Len(t, sr.Ended(), n)
	for _, s := range sr.Ended() {
		assert.Equal(t, "GET /items/{id}", s.Name())
		assert.Equal(t, "/items/{id}", spanAttrsMap(s)["http.route"])
	}
}

func TestMatch_ConcurrentSharedRouteMatch(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)
	defer span.End()

	r := mux.NewRouter()
	route := r.PathPrefix("/api").Path("/items/{id}")
	req := newRequestWithSpan(http.MethodGet, "/api/items/7", span)

	var match mux.RouteMatch
	match.Route = route
	match.MatchErr = mux.ErrMethodMismatch

	rootCtx := hooktest.NewMockHookContext(r, req, &match)
	BeforeMatch(rootCtx, r, req, &match)

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		childCtx := hooktest.NewMockHookContext(r, req, &match)
		BeforeMatch(childCtx, r, req, &match)
		if data, ok := childCtx.GetData().(*matchHookData); ok && data != nil {
			// Give each child its own RouteMatch copy so children write matchFailed
			// without racing on match.MatchErr itself.
			childMatch := match
			data.match = &childMatch
		}
		wg.Go(func() {
			<-start
			AfterMatch(childCtx, true)
		})
	}

	match.MatchErr = nil
	close(start)
	AfterMatch(rootCtx, true)
	wg.Wait()

	_, stillStored := activeMatches.Load(&match)
	assert.False(t, stillStored, "root AfterMatch must clean up activeMatches entry")
	_ = sr
}
