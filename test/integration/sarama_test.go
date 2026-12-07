// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build integration

package test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"go.opentelemetry.io/otelc-contrib/test/testutil"
)

// TestSaramaClient runs the instrumented saramaclient app against an
// in-process sarama.MockBroker. MockBroker does not store produced records, so
// the consume subtests feed the headers a produce returned into a fetch
// response: they prove injection and extraction, not broker storage.
func TestSaramaClient(t *testing.T) {
	testutil.Build(t, "", "saramaclient", "go", "build", "-a")

	start := func(t *testing.T, broker *sarama.MockBroker) (*testutil.TestFixture, int) {
		t.Helper()
		f := testutil.NewTestFixture(t)
		port := testutil.FreePort(t)
		f.Start("saramaclient",
			"-broker-addr="+broker.Addr(),
			fmt.Sprintf("-front-port=%d", port),
		)
		testutil.WaitForTCP(t, fmt.Sprintf("127.0.0.1:%d", port))
		return f, port
	}

	t.Run("SyncProduceAndConsume", func(t *testing.T) {
		broker := startKafkaMock(t)
		f, port := start(t, broker)

		var produced struct {
			Partition int32                `json:"partition"`
			Headers   []sarama.RecordHeader `json:"headers"`
		}
		require.NoError(t, json.Unmarshal([]byte(hitEndpoint(t, port, "/produce")), &produced))
		require.Equal(t, int32(0), produced.Partition)

		f.WaitForSpans(2)
		server := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			func(s ptrace.Span) bool { return s.Name() == "GET /produce" })
		send := testutil.RequireSpan(t, f.Traces(), testutil.IsProducer,
			func(s ptrace.Span) bool { return s.Name() == "orders send" })
		require.Equal(t, server.TraceID(), send.TraceID())
		require.Equal(t, server.SpanID(), send.ParentSpanID())
		require.NotEqual(t, ptrace.StatusCodeError, send.Status().Code())
		testutil.RequireSaramaProducerSemconv(t, send, "orders", broker.Addr())
		testutil.RequireAttribute(t, send, "messaging.destination.partition.id", "0")
		testutil.RequireAttribute(t, send, "messaging.kafka.offset", int64(0))

		headers := make([]*sarama.RecordHeader, 0, len(produced.Headers))
		traceparent := ""
		for i := range produced.Headers {
			headers = append(headers, &produced.Headers[i])
			if string(produced.Headers[i].Key) == "traceparent" {
				traceparent = string(produced.Headers[i].Value)
			}
		}
		require.Equal(t, fmt.Sprintf("00-%s-%s-01", send.TraceID(), send.SpanID()), traceparent)

		setFetch(t, broker, headers, 1)
		require.Contains(t, hitEndpoint(t, port, "/consume"), "received")

		f.WaitForSpans(4)
		receive := testutil.RequireSpan(t, f.Traces(), testutil.IsConsumer,
			func(s ptrace.Span) bool { return s.Name() == "orders receive" })
		require.Equal(t, send.TraceID(), receive.TraceID())
		require.Equal(t, send.SpanID(), receive.ParentSpanID())
		testutil.RequireSaramaConsumerSemconv(t, receive, "orders", "0", 0)
		testutil.RequireNoDanglingParents(t, f.Traces())
	})

	// Without Metadata, the send span must still be a child of the HTTP
	// server span that called SendMessage.
	t.Run("SyncProduceWithoutMetadata", func(t *testing.T) {
		broker := startKafkaMock(t)
		f, port := start(t, broker)

		hitEndpoint(t, port, "/produce-bare")

		f.WaitForSpans(2)
		server := testutil.RequireSpan(t, f.Traces(), testutil.IsServer,
			func(s ptrace.Span) bool { return s.Name() == "GET /produce-bare" })
		send := testutil.RequireSpan(t, f.Traces(), testutil.IsProducer)
		require.Equal(t, server.TraceID(), send.TraceID())
		require.Equal(t, server.SpanID(), send.ParentSpanID())
	})

	// Sends batched on the dispatcher goroutine are in flight together; none
	// may become the parent of another.
	t.Run("AsyncInFlightSendsAreSeparateTraces", func(t *testing.T) {
		broker := startKafkaMock(t)
		f, port := start(t, broker)

		require.Contains(t, hitEndpoint(t, port, "/produce-async?n=3"), "sent 3")

		f.WaitForSpans(4)
		sends := 0
		traces := map[string]bool{}
		for _, s := range testutil.AllSpans(f.Traces()) {
			if s.Kind() != ptrace.SpanKindProducer {
				continue
			}
			sends++
			require.True(t, s.ParentSpanID().IsEmpty(), "send span %s has parent %s", s.SpanID(), s.ParentSpanID())
			traces[s.TraceID().String()] = true
		}
		require.Equal(t, 3, sends)
		require.Len(t, traces, 3)
	})

	// A reader slower than Consumer.MaxProcessingTime makes sarama re-run the
	// interceptors on the message it is blocked on; each message must still
	// get one receive span.
	t.Run("SlowConsumerOneSpanPerMessage", func(t *testing.T) {
		broker := startKafkaMock(t)
		f, port := start(t, broker)

		setFetch(t, broker, nil, 2)
		require.Contains(t, hitEndpoint(t, port, "/consume?n=2&delay=400ms"), "offsets=[0 1]")

		f.WaitForSpans(3)
		// Give a duplicate time to be exported before counting.
		time.Sleep(time.Second)
		offsets := map[int64]int{}
		for _, s := range testutil.AllSpans(f.Traces()) {
			if s.Kind() != ptrace.SpanKindConsumer {
				continue
			}
			offset, ok := s.Attributes().Get("messaging.kafka.offset")
			require.True(t, ok)
			offsets[offset.Int()]++
		}
		require.Equal(t, map[int64]int{0: 1, 1: 1}, offsets)
	})

	t.Run("ConsumerGroup", func(t *testing.T) {
		broker := startKafkaGroupMock(t)
		f, port := start(t, broker)

		var consumed struct {
			Group string `json:"group"`
			Topic string `json:"topic"`
			Value string `json:"value"`
		}
		require.NoError(t, json.Unmarshal([]byte(hitEndpoint(t, port, "/consume-group")), &consumed))
		require.Equal(t, "orders-group", consumed.Group)
		require.Equal(t, "hello", consumed.Value)

		f.WaitForSpans(2)
		receive := testutil.RequireSpan(t, f.Traces(), testutil.IsConsumer,
			func(s ptrace.Span) bool { return s.Name() == "orders receive" })
		testutil.RequireSaramaConsumerSemconv(t, receive, "orders", "0", 0)
		testutil.RequireAttribute(t, receive, "messaging.consumer.group.name", "orders-group")
	})
}

func kafkaAPIVersions(t *testing.T) *sarama.MockApiVersionsResponse {
	return sarama.NewMockApiVersionsResponse(t).SetApiKeys([]sarama.ApiVersionsResponseKey{
		{ApiKey: 0, MinVersion: 0, MaxVersion: 3},  // Produce
		{ApiKey: 1, MinVersion: 0, MaxVersion: 4},  // Fetch
		{ApiKey: 2, MinVersion: 0, MaxVersion: 5},  // Offset
		{ApiKey: 3, MinVersion: 0, MaxVersion: 8},  // Metadata
		{ApiKey: 8, MinVersion: 0, MaxVersion: 3},  // OffsetCommit
		{ApiKey: 9, MinVersion: 0, MaxVersion: 5},  // OffsetFetch
		{ApiKey: 10, MinVersion: 0, MaxVersion: 4}, // FindCoordinator
		{ApiKey: 11, MinVersion: 0, MaxVersion: 4}, // JoinGroup
		{ApiKey: 12, MinVersion: 0, MaxVersion: 3}, // Heartbeat
		{ApiKey: 13, MinVersion: 0, MaxVersion: 3}, // LeaveGroup
		{ApiKey: 14, MinVersion: 0, MaxVersion: 3}, // SyncGroup
	})
}

func kafkaMockHandlers(t *testing.T, broker *sarama.MockBroker) map[string]sarama.MockResponse {
	return map[string]sarama.MockResponse{
		"ApiVersionsRequest": kafkaAPIVersions(t),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).
			SetBroker(broker.Addr(), broker.BrokerID()).
			SetLeader("orders", 0, broker.BrokerID()),
		"ProduceRequest": sarama.NewMockProduceResponse(t),
		"OffsetRequest": sarama.NewMockOffsetResponse(t).
			SetOffset("orders", 0, sarama.OffsetNewest, 1).
			SetOffset("orders", 0, sarama.OffsetOldest, 0),
	}
}

// startKafkaMock starts a broker that answers metadata, produce and offset
// requests for topic "orders", partition 0.
func startKafkaMock(t *testing.T) *sarama.MockBroker {
	t.Helper()
	broker := sarama.NewMockBroker(t, 1)
	broker.SetHandlerByMap(kafkaMockHandlers(t, broker))
	t.Cleanup(broker.Close)
	return broker
}

// fetchResponses returns a fetch with n records at offsets 0..n-1, each with
// headers, followed by empty fetches.
func fetchResponses(headers []*sarama.RecordHeader, n int) sarama.MockResponse {
	fetch := &sarama.FetchResponse{Version: 4}
	for i := range n {
		fetch.AddRecord("orders", 0, nil, sarama.StringEncoder("hello"), int64(i))
	}
	block := fetch.GetBlock("orders", 0)
	block.HighWaterMarkOffset = int64(n)
	for _, r := range block.RecordsSet[0].RecordBatch.Records {
		r.Headers = headers
	}
	empty := &sarama.FetchResponse{Version: 4}
	empty.AddError("orders", 0, sarama.ErrNoError)
	empty.GetBlock("orders", 0).HighWaterMarkOffset = int64(n)
	return sarama.NewMockSequence(fetch, empty)
}

// setFetch makes broker serve n records from offset 0.
func setFetch(t *testing.T, broker *sarama.MockBroker, headers []*sarama.RecordHeader, n int) {
	t.Helper()
	handlers := kafkaMockHandlers(t, broker)
	handlers["OffsetRequest"] = sarama.NewMockOffsetResponse(t).
		SetOffset("orders", 0, sarama.OffsetNewest, int64(n)).
		SetOffset("orders", 0, sarama.OffsetOldest, 0)
	handlers["FetchRequest"] = fetchResponses(headers, n)
	broker.SetHandlerByMap(handlers)
}

// startKafkaGroupMock starts a broker that coordinates one session of
// "orders-group" over "orders" partition 0 and delivers one record.
func startKafkaGroupMock(t *testing.T) *sarama.MockBroker {
	t.Helper()
	broker := sarama.NewMockBroker(t, 2)
	t.Cleanup(broker.Close)

	broker.SetHandlerByMap(map[string]sarama.MockResponse{
		"ApiVersionsRequest": kafkaAPIVersions(t),
		"MetadataRequest": sarama.NewMockMetadataResponse(t).
			SetBroker(broker.Addr(), broker.BrokerID()).
			SetLeader("orders", 0, broker.BrokerID()),
		"OffsetRequest": sarama.NewMockOffsetResponse(t).
			SetOffset("orders", 0, sarama.OffsetOldest, 0).
			SetOffset("orders", 0, sarama.OffsetNewest, 1),
		"FindCoordinatorRequest": sarama.NewMockFindCoordinatorResponse(t).
			SetCoordinator(sarama.CoordinatorGroup, "orders-group", broker),
		"JoinGroupRequest": sarama.NewMockJoinGroupResponse(t).
			SetGroupProtocol(sarama.RangeBalanceStrategyName).
			SetMemberId("test-member"),
		"SyncGroupRequest": sarama.NewMockSyncGroupResponse(t).SetMemberAssignment(
			&sarama.ConsumerGroupMemberAssignment{
				Version: 0,
				Topics:  map[string][]int32{"orders": {0}},
			},
		),
		"HeartbeatRequest":    sarama.NewMockHeartbeatResponse(t),
		"LeaveGroupRequest":   sarama.NewMockLeaveGroupResponse(t),
		"OffsetCommitRequest": sarama.NewMockOffsetCommitResponse(t),
		"OffsetFetchRequest": sarama.NewMockOffsetFetchResponse(t).
			SetOffset("orders-group", "orders", 0, 0, "", sarama.ErrNoError).
			SetError(sarama.ErrNoError),
		"FetchRequest": fetchResponses(nil, 1),
	})
	return broker
}
