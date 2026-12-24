// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	httpsemconv "go.opentelemetry.io/otelc-contrib/instrumentation/net/http/otelchttp/semconv"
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

func newChiRequestWithContext(method, target string, span trace.Span) (*http.Request, *chi.Context) {
	rctx := chi.NewRouteContext()

	ctx := context.WithValue(context.Background(), chi.RouteCtxKey, rctx)
	if span != nil {
		ctx = trace.ContextWithSpan(ctx, span)
	}
	req := httptest.NewRequest(method, target, nil).WithContext(ctx)
	return req, rctx
}

func spanAttrsMap(span sdktrace.ReadOnlySpan) map[string]any {
	attrs := make(map[string]any, len(span.Attributes()))
	for _, a := range span.Attributes() {
		attrs[string(a.Key)] = a.Value.AsInterface()
	}
	return attrs
}

func TestRouteHTTP_UpdatesSpanNameAndRoute(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/users/42", span)

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/users/{id}")
	AfterRouteHTTP(ictx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored, "root AfterRouteHTTP must clean up activeRoutes entry")

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET /users/{id}", ended.Name())
	assert.Equal(t, "/users/{id}", spanAttrsMap(ended)["http.route"])
}

func TestRouteHTTP_SubrouterMatched(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodPost)

	rootMux := chi.NewRouter()
	subMux := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodPost, "/api/v1/items/99", span)

	rootCtx := hooktest.NewMockHookContext(rootMux, rec, req)
	BeforeRouteHTTP(rootCtx, rootMux, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/api/v1/*")
	req.Pattern = "/api/v1/*"

	subCtx := hooktest.NewMockHookContext(subMux, rec, req)
	BeforeRouteHTTP(subCtx, subMux, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/items/{id}")
	req.Pattern = "/api/v1/items/{id}"

	AfterRouteHTTP(subCtx)
	AfterRouteHTTP(rootCtx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "POST /api/v1/items/{id}", ended.Name())
	assert.Equal(t, "/api/v1/items/{id}", spanAttrsMap(ended)["http.route"])
}

func TestRouteHTTP_SubrouterUnmatchedPreservesPatternAndSkipsSpan(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	rootMux := chi.NewRouter()
	subMux := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/api/v1/missing", span)

	rootCtx := hooktest.NewMockHookContext(rootMux, rec, req)
	BeforeRouteHTTP(rootCtx, rootMux, rec, req)
	// Parent mount matched /api/v1/* and set req.Pattern before delegating.
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/api/v1/*")
	req.Pattern = "/api/v1/*"

	subCtx := hooktest.NewMockHookContext(subMux, rec, req)
	BeforeRouteHTTP(subCtx, subMux, rec, req)
	// Subrouter fails to find a route (404/405), so RoutePatterns does not grow.

	AfterRouteHTTP(subCtx)
	AfterRouteHTTP(rootCtx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored)
	assert.Equal(t, "/api/v1/*", req.Pattern, "hook must not mutate req.Pattern on unmatched subrouter")

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute, "http.route must not be set on unmatched subrouter")
}

func TestRouteHTTP_SubrouterWithContextUnmatchedPreservesPattern(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	type ctxKey struct{}
	rootMux := chi.NewRouter()
	subMux := chi.NewRouter()
	rec := httptest.NewRecorder()
	rootReq, rctx := newChiRequestWithContext(http.MethodGet, "/api/v2/missing", span)

	rootCtx := hooktest.NewMockHookContext(rootMux, rec, rootReq)
	BeforeRouteHTTP(rootCtx, rootMux, rec, rootReq)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/api/v2/*")
	rootReq.Pattern = "/api/v2/*"

	// Simulate middleware inside subrouter calling r.WithContext(...) before subrouter routeHTTP.
	subReq := rootReq.WithContext(context.WithValue(rootReq.Context(), ctxKey{}, "sub"))
	subCtx := hooktest.NewMockHookContext(subMux, rec, subReq)
	BeforeRouteHTTP(subCtx, subMux, rec, subReq)

	AfterRouteHTTP(subCtx)
	AfterRouteHTTP(rootCtx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored)
	assert.Equal(t, "/api/v2/*", subReq.Pattern)
	assert.Equal(t, "/api/v2/*", rootReq.Pattern)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute)
}

func TestRouteHTTP_SubrouterWithContextMatched(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodPost)

	type ctxKey struct{}
	rootMux := chi.NewRouter()
	subMux := chi.NewRouter()
	rec := httptest.NewRecorder()
	rootReq, rctx := newChiRequestWithContext(http.MethodPost, "/api/v2/items/99", span)

	rootCtx := hooktest.NewMockHookContext(rootMux, rec, rootReq)
	BeforeRouteHTTP(rootCtx, rootMux, rec, rootReq)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/api/v2/*")
	rootReq.Pattern = "/api/v2/*"

	subReq := rootReq.WithContext(context.WithValue(rootReq.Context(), ctxKey{}, "sub"))
	subCtx := hooktest.NewMockHookContext(subMux, rec, subReq)
	BeforeRouteHTTP(subCtx, subMux, rec, subReq)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/items/{id}")
	subReq.Pattern = "/api/v2/items/{id}"

	AfterRouteHTTP(subCtx)
	AfterRouteHTTP(rootCtx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored)
	assert.Equal(t, "/api/v2/*", rootReq.Pattern, "hook must not mutate req.Pattern")
	assert.Equal(t, "/api/v2/items/{id}", subReq.Pattern)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "POST /api/v2/items/{id}", ended.Name())
	assert.Equal(t, "/api/v2/items/{id}", spanAttrsMap(ended)["http.route"])
}

func TestRouteHTTP_EmptyRoutePatternIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/empty", span)
	req.Pattern = "/outer"

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	req.Pattern = "/temporary"
	rctx.RoutePatterns = append(rctx.RoutePatterns, "")
	AfterRouteHTTP(ictx)

	assert.Equal(t, "/temporary", req.Pattern)

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET", sr.Ended()[0].Name())
	_, hasRoute := spanAttrsMap(sr.Ended()[0])["http.route"]
	assert.False(t, hasRoute)
}

func TestRouteHTTP_RootUnmatchedIsNoop(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/does-not-exist", span)

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	AfterRouteHTTP(ictx)

	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute)
}

func TestRouteHTTP_RealChiRouterFlow(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ictx := hooktest.NewMockHookContext(r, w, req)
			BeforeRouteHTTP(ictx, r, w, req)
			next.ServeHTTP(w, req)
			AfterRouteHTTP(ictx) //nolint:contextcheck // request context is carried via ictx hook data
		})
	})
	r.Get("/hello/{name}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/hello/world", nil).
		WithContext(trace.ContextWithSpan(context.Background(), span))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	span.End()
	require.Equal(t, http.StatusOK, rec.Code)
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET /hello/{name}", ended.Name())
	assert.Equal(t, "/hello/{name}", spanAttrsMap(ended)["http.route"])
}

func TestRouteHTTP_DisabledInstrumentationSkips(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "chi")
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/users/42", span)

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/users/{id}")
	AfterRouteHTTP(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	ended := sr.Ended()[0]
	assert.Equal(t, "GET", ended.Name())
	_, hasRoute := spanAttrsMap(ended)["http.route"]
	assert.False(t, hasRoute)
}

func TestRouteHTTP_EnabledAllowlist(t *testing.T) {
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "chi")
	sr, tr := setupContextTracer(t)
	_, span := tr.Start(context.Background(), http.MethodGet)

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	req, rctx := newChiRequestWithContext(http.MethodGet, "/users/42", span)

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/users/{id}")
	AfterRouteHTTP(ictx)

	span.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, "GET /users/{id}", sr.Ended()[0].Name())
	assert.Equal(t, "/users/{id}", spanAttrsMap(sr.Ended()[0])["http.route"])
}

func TestRouteHTTP_GuardsAndNonRecordingSpan(t *testing.T) {
	sr, _ := setupContextTracer(t)
	mx := chi.NewRouter()
	rec := httptest.NewRecorder()

	// Nil request.
	ictxNil := hooktest.NewMockHookContext(mx, rec, (*http.Request)(nil))
	BeforeRouteHTTP(ictxNil, mx, rec, nil)
	AfterRouteHTTP(ictxNil)

	// Request without chi.RouteContext.
	reqNoCtx := httptest.NewRequest(http.MethodGet, "/users/42", nil)
	ictxNoRouteCtx := hooktest.NewMockHookContext(mx, rec, reqNoCtx)
	BeforeRouteHTTP(ictxNoRouteCtx, mx, rec, reqNoCtx)
	AfterRouteHTTP(ictxNoRouteCtx)

	// Non-recording span (no active span in context).
	reqNoSpan, rctx := newChiRequestWithContext(http.MethodGet, "/users/42", nil)
	ictxNoSpan := hooktest.NewMockHookContext(mx, rec, reqNoSpan)
	BeforeRouteHTTP(ictxNoSpan, mx, rec, reqNoSpan)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/users/{id}")
	AfterRouteHTTP(ictxNoSpan)

	assert.Empty(t, sr.Ended())
}

func TestRouteHTTP_ConcurrentRequests(t *testing.T) {
	sr, tr := setupContextTracer(t)
	mx := chi.NewRouter()

	const n = 32
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, span := tr.Start(context.Background(), http.MethodGet)
			defer span.End()

			rec := httptest.NewRecorder()
			req, rctx := newChiRequestWithContext(http.MethodGet, "/items/7", span)
			ictx := hooktest.NewMockHookContext(mx, rec, req)
			BeforeRouteHTTP(ictx, mx, rec, req)
			rctx.RoutePatterns = append(rctx.RoutePatterns, "/items/{id}")
			AfterRouteHTTP(ictx)
		})
	}
	wg.Wait()

	require.Len(t, sr.Ended(), n)
	for _, s := range sr.Ended() {
		assert.Equal(t, "GET /items/{id}", s.Name())
		assert.Equal(t, "/items/{id}", spanAttrsMap(s)["http.route"])
	}
}

type countingSpan struct {
	trace.Span
	setNameCalls atomic.Int32
}

func (s *countingSpan) SetName(name string) {
	s.setNameCalls.Add(1)
	s.Span.SetName(name)
}

func TestRouteHTTP_ConcurrentSharedRouteContext(t *testing.T) {
	sr, tr := setupContextTracer(t)
	_, rawSpan := tr.Start(context.Background(), http.MethodGet)
	span := &countingSpan{Span: rawSpan}

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	rootReq, rctx := newChiRequestWithContext(http.MethodGet, "/shared/42", span)
	rootCtx := hooktest.NewMockHookContext(mx, rec, rootReq)
	BeforeRouteHTTP(rootCtx, mx, rec, rootReq)
	// Simulate a route match already recorded on the shared RouteContext.
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/shared/{id}")

	const workers = 16
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range workers {
		childReq := rootReq.Clone(rootReq.Context())
		childCtx := hooktest.NewMockHookContext(mx, rec, childReq)
		BeforeRouteHTTP(childCtx, mx, rec, childReq)
		// Ensure prevLen < len(rctx.RoutePatterns) for every worker if it won the race.
		if data, ok := childCtx.GetData().(*routeHookData); ok && data != nil {
			data.prevLen = 0
		}
		wg.Go(func() {
			<-start
			AfterRouteHTTP(childCtx)
		})
	}
	close(start)
	wg.Wait()

	AfterRouteHTTP(rootCtx)
	_, stillStored := activeRoutes.Load(rctx)
	assert.False(t, stillStored, "root AfterRouteHTTP must clean up activeRoutes entry")

	rawSpan.End()
	require.Len(t, sr.Ended(), 1)
	assert.Equal(t, int32(1), span.setNameCalls.Load(), "route resolution must update the span exactly once")
	assert.Equal(t, "GET /shared/{id}", sr.Ended()[0].Name())
	assert.Equal(t, "/shared/{id}", spanAttrsMap(sr.Ended()[0])["http.route"])
}

func TestRouteHTTP_RecordsRouteOnServerRouteHolder(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(context.Background())
	_, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	rctx := chi.NewRouteContext()
	req := httptest.NewRequest(http.MethodGet, "/c/items/8", nil).
		WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/c/items/{id}")
	AfterRouteHTTP(ictx)

	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/c/items/{id}", got)
}

func TestRouteHTTP_InnerDeeperRoutePreserved(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(context.Background())
	_, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	rctx := chi.NewRouteContext()
	req := httptest.NewRequest(http.MethodGet, "/c/items/8", nil).
		WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/c/*")

	httpsemconv.EnterServerRoute(req.Context())
	httpsemconv.SetServerRoute(req.Context(), "/items/{id}")
	httpsemconv.LeaveServerRoute(req.Context())

	AfterRouteHTTP(ictx)

	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/items/{id}", got)
}

func TestRouteHTTP_NestedUnderOuterRouterOverridesOuterRoute(t *testing.T) {
	_, tr := setupContextTracer(t)
	ctx := httpsemconv.WithServerRoute(context.Background())
	_, span := tr.Start(ctx, http.MethodGet)
	defer span.End()

	httpsemconv.EnterServerRoute(ctx)
	httpsemconv.SetServerRoute(ctx, "/outer/*")

	mx := chi.NewRouter()
	rec := httptest.NewRecorder()
	rctx := chi.NewRouteContext()
	req := httptest.NewRequest(http.MethodGet, "/c/items/8", nil).
		WithContext(context.WithValue(ctx, chi.RouteCtxKey, rctx))

	ictx := hooktest.NewMockHookContext(mx, rec, req)
	BeforeRouteHTTP(ictx, mx, rec, req)
	rctx.RoutePatterns = append(rctx.RoutePatterns, "/c/items/{id}")
	AfterRouteHTTP(ictx)
	httpsemconv.LeaveServerRoute(ctx)

	got, ok := httpsemconv.ServerRoute(ctx)
	require.True(t, ok)
	assert.Equal(t, "/c/items/{id}", got)
}
