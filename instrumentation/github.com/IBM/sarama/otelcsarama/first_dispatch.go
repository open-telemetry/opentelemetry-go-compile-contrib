//go:build ignore

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sarama

import _ "unsafe"

// This file is added to package sarama at compile time. The dispatcher runs the
// producer interceptors on every retry of a message and on its internal fin
// control messages. A dispatch is a message's first one exactly when it has not
// been retried and carries no control flag, and only this package can read
// those two unexported fields.

//go:linkname otelcRegisterFirstDispatchFunc go.opentelemetry.io/otelc-contrib/instrumentation/github.com/IBM/sarama/otelcsarama.registerFirstDispatchFunc
func otelcRegisterFirstDispatchFunc(f func(*ProducerMessage) bool)

func init() {
	otelcRegisterFirstDispatchFunc(func(msg *ProducerMessage) bool {
		return msg.retries == 0 && msg.flags == 0
	})
}
