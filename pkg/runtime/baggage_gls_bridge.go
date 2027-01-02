//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package runtime

import goruntime "runtime"

func init() {
	registerBaggageGLSFuncs(func(value any) any {
		previous := goruntime.GetBaggageContainerFromGLS()
		goruntime.SetBaggageContainerToGLS(value)
		return previous
	}, goruntime.GetBaggageContainerFromGLS)
}
