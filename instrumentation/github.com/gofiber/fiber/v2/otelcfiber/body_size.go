// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"github.com/gofiber/fiber/v2"
)

const (
	minInformationalStatus = 100
	maxInformationalStatus = 199
)

func requestBodySize(c *fiber.Ctx) int64 {
	request := c.Request()
	if size := request.Header.ContentLength(); size > 0 {
		return int64(size)
	}
	if request.IsBodyStream() {
		return 0
	}
	return int64(len(request.Body()))
}

// responseBodySize reports the bytes fasthttp will write for the response
// body. fasthttp suppresses the wire body only when RequestHeader.IsHead()
// matches exact "HEAD", which is unaffected by Fiber's mutable c.Method()
// override and does not suppress custom case variants such as lowercase "head"
// registered via fiber.Config.RequestMethods.
//
// Because this hook runs when (*App).next returns, it cannot observe mutations
// performed later in (*App).handler, such as the deprecated fiber.Config.ETag
// post-processing (deprecated since Fiber v2.0.6 in favor of middleware/etag,
// which runs inside (*App).next and is observed accurately).
func responseBodySize(c *fiber.Ctx, nextErr error) int64 {
	if nextErr != nil || c.Request().Header.IsHead() {
		return 0
	}
	response := c.Response()
	status := response.StatusCode()
	if status >= minInformationalStatus && status <= maxInformationalStatus ||
		status == fiber.StatusNoContent || status == fiber.StatusNotModified {
		return 0
	}
	if response.IsBodyStream() {
		if size := response.Header.ContentLength(); size > 0 {
			return int64(size)
		}
		return 0
	}
	return int64(len(response.Body()))
}
