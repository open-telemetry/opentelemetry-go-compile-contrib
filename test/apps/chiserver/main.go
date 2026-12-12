// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main is a minimal chi server used for integration instrumentation testing.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

const readHeaderTimeout = 5 * time.Second

type subrouterCtxKey struct{}

func main() {
	port := flag.String("port", "8080", "port to listen on")
	flag.Parse()

	r := chi.NewRouter()
	r.Use(middleware.StripSlashes)

	r.Get("/hello/{name}", func(w http.ResponseWriter, req *http.Request) {
		_ = chi.URLParam(req, "name")
		w.WriteHeader(http.StatusOK)
	})

	r.Group(func(r chi.Router) {
		r.Get("/group/{item}", func(w http.ResponseWriter, req *http.Request) {
			_ = chi.URLParam(req, "item")
			w.WriteHeader(http.StatusOK)
		})
	})

	r.Route("/api", func(r chi.Router) {
		r.Get("/users/{id}", func(w http.ResponseWriter, req *http.Request) {
			_ = chi.URLParam(req, "id")
			w.WriteHeader(http.StatusOK)
		})
	})

	r.Route("/v2", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				req = req.WithContext(context.WithValue(req.Context(), subrouterCtxKey{}, "v2"))
				next.ServeHTTP(w, req)
			})
		})
		r.Get("/items/{id}", func(w http.ResponseWriter, req *http.Request) {
			_ = chi.URLParam(req, "id")
			w.WriteHeader(http.StatusOK)
		})
	})

	r.Get("/status/{code}", func(w http.ResponseWriter, req *http.Request) {
		code, err := strconv.Atoi(chi.URLParam(req, "code"))
		if err != nil || code < 100 || code > 599 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(code)
	})

	srv := &http.Server{
		Addr:              ":" + *port,
		Handler:           r,
		ReadHeaderTimeout: readHeaderTimeout,
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Error("server error", "error", err)
		os.Exit(1)
	}
}
