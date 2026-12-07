// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package main provides a minimal IBM/sarama client for integration testing.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/IBM/sarama"
)

const (
	topic   = "orders"
	groupID = "orders-group"
)

var (
	brokerAddr = flag.String("broker-addr", "localhost:9092", "Kafka broker address")
	frontPort  = flag.Int("front-port", 8080, "port for HTTP frontend")
)

func main() {
	flag.Parse()

	// Most clients are created per request, so each request runs against
	// whatever the test has configured on the broker by then. The producer for
	// /produce-bare is created at startup, outside any request, as long-lived
	// producers usually are: its dispatcher goroutine has no request span.
	shared, err := sarama.NewSyncProducer([]string{*brokerAddr}, newConfig())
	if err != nil {
		log.Fatalf("sync producer: %v", err)
	}
	defer func() { _ = shared.Close() }()

	mux := http.NewServeMux()
	mux.HandleFunc("/produce", produceHandler(nil))
	mux.HandleFunc("/produce-bare", produceHandler(shared))
	mux.HandleFunc("/produce-async", produceAsyncHandler)
	mux.HandleFunc("/consume", consumeHandler)
	mux.HandleFunc("/consume-group", consumeGroupHandler)

	server := &http.Server{
		Addr:              fmt.Sprintf(":%d", *frontPort),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("frontend server: %v", err)
		}
	}()
	log.Printf("listening on :%d", *frontPort)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
}

// newConfig pins Kafka 0.11, the first version with record headers, so the
// injected trace context goes on the wire and the mock broker's responses
// match the request versions.
func newConfig() *sarama.Config {
	config := sarama.NewConfig()
	config.Version = sarama.V0_11_0_0
	config.Producer.Return.Successes = true
	config.Producer.Return.Errors = true
	config.Consumer.Return.Errors = true
	return config
}

// produceHandler sends one message with SyncProducer.SendMessage. With a nil
// shared producer it creates one for the request and puts the request context
// in ProducerMessage.Metadata. With a shared producer it sets no Metadata, so
// the instrumentation must find the caller's span on its own.
func produceHandler(shared sarama.SyncProducer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		msg := &sarama.ProducerMessage{Topic: topic, Value: sarama.StringEncoder("hello")}
		producer := shared
		if producer == nil {
			var err error
			producer, err = sarama.NewSyncProducer([]string{*brokerAddr}, newConfig())
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer func() { _ = producer.Close() }()
			msg.Metadata = r.Context()
		}
		partition, offset, err := producer.SendMessage(msg)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Partition int32                `json:"partition"`
			Offset    int64                `json:"offset"`
			Headers   []sarama.RecordHeader `json:"headers"`
		}{partition, offset, msg.Headers})
	}
}

// produceAsyncHandler sends n messages through an AsyncProducer without
// Metadata and waits for every result. The producer batches them, so all are
// in flight on the dispatcher goroutine at once.
func produceAsyncHandler(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 1 {
		n = 2
	}
	config := newConfig()
	config.Producer.Flush.Messages = n
	config.Producer.Flush.Frequency = time.Second
	producer, err := sarama.NewAsyncProducer([]string{*brokerAddr}, config)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = producer.Close() }()

	for i := range n {
		producer.Input() <- &sarama.ProducerMessage{Topic: topic, Value: sarama.StringEncoder(strconv.Itoa(i))}
	}
	for range n {
		select {
		case <-producer.Successes():
		case pErr := <-producer.Errors():
			http.Error(w, pErr.Error(), http.StatusBadGateway)
			return
		case <-r.Context().Done():
			return
		}
	}
	_, _ = fmt.Fprintf(w, "sent %d\n", n)
}

// consumeHandler reads n messages from partition 0 with a plain consumer.
// delay > 0 makes the reader slower than Consumer.MaxProcessingTime, with an
// unbuffered Messages channel, so sarama re-runs the interceptors on the
// message it is blocked on.
func consumeHandler(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(r.URL.Query().Get("n"))
	if err != nil || n < 1 {
		n = 1
	}
	delay, _ := time.ParseDuration(r.URL.Query().Get("delay"))

	config := newConfig()
	if delay > 0 {
		config.ChannelBufferSize = 0
		config.Consumer.MaxProcessingTime = delay / 4
	}
	consumer, err := sarama.NewConsumer([]string{*brokerAddr}, config)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = consumer.Close() }()

	pc, err := consumer.ConsumePartition(topic, 0, sarama.OffsetOldest)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = pc.Close() }()

	offsets := make([]int64, 0, n)
	timeout := time.After(10 * time.Second)
	for len(offsets) < n {
		time.Sleep(delay)
		select {
		case m := <-pc.Messages():
			offsets = append(offsets, m.Offset)
		case cErr := <-pc.Errors():
			http.Error(w, cErr.Err.Error(), http.StatusBadGateway)
			return
		case <-timeout:
			http.Error(w, "timed out waiting for messages", http.StatusGatewayTimeout)
			return
		}
	}
	_, _ = fmt.Fprintf(w, "received offsets=%v\n", offsets)
}

// singleMessageHandler is a ConsumerGroupHandler that consumes one record and
// ends the session.
type singleMessageHandler struct {
	message *sarama.ConsumerMessage
	done    chan struct{}
}

func (*singleMessageHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (*singleMessageHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *singleMessageHandler) ConsumeClaim(sess sarama.ConsumerGroupSession, claim sarama.ConsumerGroupClaim) error {
	select {
	case msg, ok := <-claim.Messages():
		if ok {
			sess.MarkMessage(msg, "")
			h.message = msg
			close(h.done)
		}
	case <-sess.Context().Done():
	}
	return nil
}

func consumeGroupHandler(w http.ResponseWriter, r *http.Request) {
	// 2.0 matches the request versions the mock group coordinator answers.
	config := newConfig()
	config.Version = sarama.V2_0_0_0
	config.Consumer.Offsets.AutoCommit.Enable = false
	// The smallest session timeout a real broker accepts by default.
	config.Consumer.Group.Session.Timeout = 6 * time.Second
	config.Consumer.Group.Heartbeat.Interval = 50 * time.Millisecond
	config.Consumer.Group.Rebalance.Retry.Backoff = 0
	group, err := sarama.NewConsumerGroup([]string{*brokerAddr}, groupID, config)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = group.Close() }()

	h := &singleMessageHandler{done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	consumeErr := make(chan error, 1)
	go func() { consumeErr <- group.Consume(ctx, []string{topic}, h) }()

	select {
	case <-h.done:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			Group  string `json:"group"`
			Topic  string `json:"topic"`
			Offset int64  `json:"offset"`
			Value  string `json:"value"`
		}{groupID, h.message.Topic, h.message.Offset, string(h.message.Value)})
	case err := <-consumeErr:
		http.Error(w, fmt.Sprintf("consumer group failed: %v", err), http.StatusBadGateway)
	case <-ctx.Done():
		http.Error(w, "timed out waiting for group message", http.StatusGatewayTimeout)
	}
}
