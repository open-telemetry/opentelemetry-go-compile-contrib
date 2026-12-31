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

func panicHandler(_ http.ResponseWriter, _ *http.Request) {
	panic("handler panic")
}

type contextKey string

func withRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), contextKey("req-id"), "123")))
	})
}

func main() {
	flag.Parse()

	addr := fmt.Sprintf(":%s", *port)
	http.HandleFunc("/hello", greetHandler)
	http.HandleFunc("/informational", informationalHandler)
	http.HandleFunc("/panic", panicHandler)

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
