// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal HTTP server for integration testing.
// This server is designed to be instrumented with the otelc compile-time tool.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

var port = flag.String("port", "8080", "The server port")

func greetHandler(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if err := json.NewEncoder(w).Encode("Hello " + name); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func informationalHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusEarlyHints)
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write([]byte("created"))
}

type contextKey string

type baggageScopeProbe struct {
	release   chan struct{}
	done      chan bool
	inherited bool
}

func baggageScopeProbeHandlers() (startHandler, releaseHandler http.HandlerFunc) {
	var mu sync.Mutex
	var pending *baggageScopeProbe
	start := func(w http.ResponseWriter, r *http.Request) {
		probe := &baggageScopeProbe{release: make(chan struct{}), done: make(chan bool, 1)}
		childReady := make(chan bool, 1)
		go func() {
			childReady <- runtime.GetBaggageFromGLS().Member("tenant").Value() == "request"
			<-probe.release
			probe.done <- runtime.GetBaggageFromGLS().Len() == 0
		}()
		inherited := <-childReady
		probe.inherited = inherited
		mu.Lock()
		pending = probe
		mu.Unlock()
		if r.URL.Query().Get("panic") == "true" {
			panic("baggage scope cleanup probe")
		}
		_, _ = fmt.Fprint(w, inherited)
	}
	release := func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		probe := pending
		pending = nil
		mu.Unlock()
		if probe == nil {
			http.Error(w, "no pending baggage scope probe", http.StatusConflict)
			return
		}
		close(probe.release)
		emptyAfterEnd := <-probe.done
		if probe.inherited && emptyAfterEnd {
			_, _ = fmt.Fprint(w, "inherited-and-empty")
			return
		}
		_, _ = fmt.Fprint(w, "stale")
	}
	return start, release
}

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey("req-id"), "123")))
	})
}

func main() {
	flag.Parse()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	addr := fmt.Sprintf(":%s", *port)
	baggageScopeProbe, baggageScopeRelease := baggageScopeProbeHandlers()
	http.HandleFunc("/hello", greetHandler)
	http.HandleFunc("/informational", informationalHandler)
	http.HandleFunc("/baggage/scope", baggageScopeProbe)
	http.HandleFunc("/baggage/release", baggageScopeRelease)

	mwMux := http.NewServeMux()
	mwMux.HandleFunc("GET /mw/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "order:%s", r.PathValue("id"))
	})
	http.Handle("/mw/", withRequestID(mwMux))

	v2Mux := http.NewServeMux()
	v2Mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "item:%s", r.PathValue("id"))
	})
	http.Handle("/v2/", http.StripPrefix("/v2", v2Mux))

	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("failed to serve: %v", err)
	}
}
