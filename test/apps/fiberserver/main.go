// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main is a minimal Fiber server used for e2e instrumentation testing.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"strconv"

	"github.com/gofiber/fiber/v2"
	fiberrecover "github.com/gofiber/fiber/v2/middleware/recover"
)

var port = flag.String("port", "8080", "port to listen on")

func main() {
	flag.Parse()

	app := fiber.New(fiber.Config{
		DisableStartupMessage: true,
	})

	app.Use(fiberrecover.New())

	// Global passthrough middleware so every request exercises the
	// (*Ctx).Next -> (*App).next re-entry path after instrumentation.
	app.Use(func(c *fiber.Ctx) error {
		return c.Next()
	})

	app.Get("/hello/:name", func(c *fiber.Ctx) error {
		name := c.Params("name")
		return c.JSON(fiber.Map{"message": "Hello " + name})
	})

	app.Post("/echo", func(c *fiber.Ctx) error {
		return c.Send(c.Body())
	})

	app.Get("/status/:code", func(c *fiber.Ctx) error {
		code, err := strconv.Atoi(c.Params("code"))
		if err != nil || code < 100 || code > 599 {
			return c.SendStatus(fiber.StatusBadRequest)
		}
		return c.SendStatus(code)
	})

	// Returns an error instead of writing a status, so the default error
	// handler turns it into a 500 after the instrumented (*App).next returns.
	app.Get("/fail", func(_ *fiber.Ctx) error {
		return errors.New("handler failed")
	})

	// Panics inside a matched route handler so fiber's recover middleware turns
	// the panic into a 500 error while unwinding the nested (*App).next frame.
	app.Get("/panic", func(_ *fiber.Ctx) error {
		panic("handler panicked")
	})

	addr := fmt.Sprintf(":%s", *port)
	if err := app.Listen(addr); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
