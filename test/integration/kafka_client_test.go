// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/kafka"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

func TestKafkaClient(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("kafka testcontainer not supported on windows")
	}
	testcontainers.SkipIfProviderIsNotHealthy(t)

	t.Parallel()
	testutil.Build(t, "", "kafkaproducer", "go", "build", "-a")
	testutil.Build(t, "", "kafkaconsumer", "go", "build", "-a")

	brokers := startKafkaContainer(t)

	t.Run("Produce", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		f.SetEnv("KAFKA_BROKERS", strings.Join(brokers, ","))

		out := f.Run("kafkaproducer", "-topic=orders")
		require.Contains(t, out, "produced message")

		span := f.RequireSingleSpan()
		require.Equal(t, "orders send", span.Name())
		require.Equal(t, ptrace.SpanKindProducer, span.Kind())

		attrs := testutil.Attrs(span)
		require.Equal(t, "kafka", attrs["messaging.system"])
		require.Equal(t, "send", attrs["messaging.operation.name"])
		require.Equal(t, "send", attrs["messaging.operation.type"])
		require.Equal(t, "orders", attrs["messaging.destination.name"])
		require.Equal(t, "order-1", attrs["messaging.kafka.message.key"])
		require.NotEmpty(t, attrs["server.address"])
	})

	t.Run("ConsumerGLSIsolation", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		f.Run("kafkaconsumer", "-gls-regression")

		traces := f.Traces()
		require.Len(t, testutil.AllSpans(traces), 3)

		parent := testutil.RequireSpan(t, traces,
			func(s ptrace.Span) bool { return s.Name() == "unrelated" },
		)
		headerless := testutil.RequireSpan(t, traces,
			func(s ptrace.Span) bool { return s.Name() == "headerless receive" },
		)
		explicit := testutil.RequireSpan(t, traces,
			func(s ptrace.Span) bool { return s.Name() == "explicit receive" },
		)

		require.Equal(t, ptrace.SpanKindConsumer, headerless.Kind())
		require.Equal(t, ptrace.SpanKindConsumer, explicit.Kind())
		require.True(t, headerless.ParentSpanID().IsEmpty(),
			"headerless read must not inherit a GLS parent")
		require.NotEqual(t, parent.TraceID(), headerless.TraceID())
		require.Equal(t, parent.TraceID(), explicit.TraceID())
		require.Equal(t, parent.SpanID(), explicit.ParentSpanID())
	})

	t.Run("Consume", func(t *testing.T) {
		f := testutil.NewTestFixture(t)
		f.SetEnv("KAFKA_BROKERS", strings.Join(brokers, ","))

		// The consumer seeds a message and reads it back from the real broker,
		// so the injected hook records a successful consumer span with the
		// resolved partition and offset.
		out := f.Run("kafkaconsumer", "-topic=orders")
		require.Contains(t, out, "consumed message")

		span := testutil.RequireSpan(t, f.Traces(),
			func(s ptrace.Span) bool { return s.Kind() == ptrace.SpanKindConsumer },
		)
		require.Equal(t, "orders receive", span.Name())
		require.NotEqual(t, ptrace.StatusCodeError, span.Status().Code())

		attrs := testutil.Attrs(span)
		require.Equal(t, "kafka", attrs["messaging.system"])
		require.Equal(t, "receive", attrs["messaging.operation.name"])
		require.Equal(t, "receive", attrs["messaging.operation.type"])
		require.Equal(t, "orders", attrs["messaging.destination.name"])
		require.Equal(t, "0", attrs["messaging.destination.partition.id"])
		require.Contains(t, attrs, "messaging.kafka.offset")
	})
}

func startKafkaContainer(t *testing.T) []string {
	ctx := t.Context()
	kafkaContainer, err := kafka.Run(ctx, "confluentinc/confluent-local:7.5.0")
	testcontainers.CleanupContainer(t, kafkaContainer)
	require.NoError(t, err)

	brokers, err := kafkaContainer.Brokers(ctx)
	require.NoError(t, err)
	return brokers
}
