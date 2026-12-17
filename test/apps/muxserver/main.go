// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main is a minimal gorilla/mux server used for integration instrumentation testing.
package main

import (
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/gorilla/mux"
)

const readHeaderTimeout = 5 * time.Second

func main() {
	port := flag.String("port", "8080", "port to listen on")
	flag.Parse()

	r := mux.NewRouter()

	r.HandleFunc("/hello/{name}", func(w http.ResponseWriter, req *http.Request) {
		_ = mux.Vars(req)["name"]
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)

	api := r.PathPrefix("/api").Subrouter()
	api.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	api.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	api.HandleFunc("/users/{id:[0-9]+}", func(w http.ResponseWriter, req *http.Request) {
		_ = mux.Vars(req)["id"]
		w.WriteHeader(http.StatusOK)
	}).Methods(http.MethodGet)

	r.HandleFunc("/status/{code}", func(w http.ResponseWriter, req *http.Request) {
		code, err := strconv.Atoi(mux.Vars(req)["code"])
		if err != nil || code < 100 || code > 599 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(code)
	}).Methods(http.MethodGet)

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
