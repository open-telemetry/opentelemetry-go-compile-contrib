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

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey("req-id"), "123")))
	})
}

func main() {
	underSpan := flag.Bool("under-span", false, "Serve with an active spawner span on the spawning goroutine")
	flag.Parse()

	addr := fmt.Sprintf(":%s", *port)
	http.HandleFunc("/hello", greetHandler)
	http.HandleFunc("/informational", informationalHandler)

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

	if *underSpan {
		// Keep a spawner span open while Serve accepts connections so
		// net/http's connection goroutines inherit it in GLS.
		_, spawner := otel.Tracer("httpserver").Start(context.Background(), "spawner")
		var endOnce sync.Once
		http.HandleFunc("/spawner/end", func(w http.ResponseWriter, _ *http.Request) {
			endOnce.Do(func() { spawner.End() })
			w.WriteHeader(http.StatusOK)
		})
	}

	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("failed to serve: %v", err)
	}
}
