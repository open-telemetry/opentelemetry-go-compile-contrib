// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package sarama provides compile-time OpenTelemetry instrumentation for
// github.com/IBM/sarama. Span semantics and limits live in README.md in this
// directory.
//
// NewClient is the single construction path shared by NewSyncProducer,
// NewAsyncProducer and NewConsumer, so hooking it once appends the OTel
// interceptors to the *Config every producer and consumer is built from.
// NewConsumerGroup and NewConsumerGroupFromClient get their own hooks so each
// group carries its own messaging.consumer.group.name, even when several groups
// share one Config or one Client.
package sarama

import (
	"context"
	goruntime "runtime"
	"slices"
	"strconv"
	"sync"
	"weak"

	"github.com/IBM/sarama"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	otelsemconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"

	"go.opentelemetry.io/otelc-contrib/instrumentation/github.com/IBM/sarama/otelcsarama/semconv"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

const (
	instrumentationName = "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/IBM/sarama/otelcsarama"
	instrumentationKey  = "SARAMA"

	// Positional arguments that the hooks replace via SetParam. NewClient's
	// signature is NewClient(addrs, conf), NewConsumerGroup's is
	// NewConsumerGroup(addrs, groupID, conf) and NewConsumerGroupFromClient's
	// is NewConsumerGroupFromClient(groupID, client).
	configParamNewClient        = 1
	configParamNewConsumerGroup = 2
	clientParamFromClient       = 1
)

func enabled() bool { return runtime.Instrumented(instrumentationKey) }

// moduleVersion is read once: runtime.ModuleVersion parses the binary's build
// info on every call, and OnSend runs for every message on sarama's single
// dispatcher goroutine, where that cost caps producer throughput.
//
//nolint:gochecknoglobals // computed once, see comment above
var moduleVersion = sync.OnceValue(runtime.ModuleVersion)

func tracer() trace.Tracer {
	return otel.GetTracerProvider().Tracer(instrumentationName,
		trace.WithInstrumentationVersion(moduleVersion()))
}

func propagator() propagation.TextMapPropagator { return otel.GetTextMapPropagator() }

// -----------------------------------------------------------------------------
// Construction: NewClient / NewConsumerGroup / NewConsumerGroupFromClient
// -----------------------------------------------------------------------------

// BeforeNewClient hands NewClient (which NewSyncProducer, NewAsyncProducer and
// NewConsumer build on) a private copy of conf carrying the OpenTelemetry
// interceptors. The interceptors hold per-client state (the broker address and
// what the configured Kafka version supports), so the caller's conf is never
// modified: a config copied from it, or from client.Config(), and passed to
// another NewClient gets interceptors of its own. A copy made for a consumer
// group already owns its interceptors and is used as is; client.Config() of a
// live client is too, as long as the new client dials the same broker. A nil
// conf is replaced with sarama.NewConfig().
func BeforeNewClient(ictx hook.HookContext, addrs []string, conf *sarama.Config) {
	if !enabled() {
		return
	}
	if conf == nil {
		conf = sarama.NewConfig()
	}
	endpoint := brokerEndpoint(addrs)
	if ownsInterceptors(conf, endpoint) {
		return
	}
	ictx.SetParam(configParamNewClient, configForClient(conf, endpoint, ""))
}

// BeforeNewConsumerGroup hands the inner NewClient a private copy of conf that
// carries its own consumerInterceptor tagged with groupID. The caller's conf is
// never mutated, so groups sharing one conf cannot overwrite each other's group
// name. A nil conf is created here, because the inner NewClient hook would
// otherwise install a group-less interceptor.
func BeforeNewConsumerGroup(ictx hook.HookContext, addrs []string, groupID string, conf *sarama.Config) {
	if !enabled() {
		return
	}
	if conf == nil {
		conf = sarama.NewConfig()
	}
	// The inner NewClient hook then runs on this copy, which already owns its
	// interceptors, and leaves it as is.
	ictx.SetParam(configParamNewConsumerGroup, configForClient(conf, brokerEndpoint(addrs), groupID))
}

// BeforeNewConsumerGroupFromClient handles groups built on an existing client,
// which may be shared by several groups. sarama reads client.Config() when it
// builds the group session, so the client is wrapped to serve a private,
// group-tagged copy while every other Client method passes through.
func BeforeNewConsumerGroupFromClient(ictx hook.HookContext, groupID string, client sarama.Client) {
	if !enabled() || client == nil {
		return
	}
	endpoint := ""
	if brokers := client.Brokers(); len(brokers) > 0 && brokers[0] != nil {
		endpoint = brokers[0].Addr()
	}
	conf := client.Config()
	if conf == nil {
		conf = sarama.NewConfig()
	}
	ictx.SetParam(clientParamFromClient, &groupClient{
		Client: client,
		conf:   configForClient(conf, endpoint, groupID),
	})
}

// groupClient wraps a sarama.Client for NewConsumerGroupFromClient, serving a
// private, group-tagged *Config while delegating every other method.
type groupClient struct {
	sarama.Client

	conf *sarama.Config
}

func (c *groupClient) Config() *sarama.Config { return c.conf }

// configForClient returns a private copy of conf with OpenTelemetry
// interceptors built for it: application interceptors are kept, OTel
// interceptors already on conf (copied along with another client's config) are
// dropped, and new ones for endpoint and groupID (empty outside a consumer
// group) are appended. Config holds no lock or atomic value, so a value copy
// is safe.
func configForClient(conf *sarama.Config, endpoint, groupID string) *sarama.Config {
	clone := *conf

	producers := make([]sarama.ProducerInterceptor, 0, len(conf.Producer.Interceptors)+1)
	for _, in := range conf.Producer.Interceptors {
		if _, ok := in.(*producerInterceptor); !ok {
			producers = append(producers, in)
		}
	}
	producers = append(producers, newProducerInterceptor(endpoint, &clone))
	clone.Producer.Interceptors = producers

	consumers := make([]sarama.ConsumerInterceptor, 0, len(conf.Consumer.Interceptors)+1)
	for _, in := range conf.Consumer.Interceptors {
		if _, ok := in.(*consumerInterceptor); !ok {
			consumers = append(consumers, in)
		}
	}
	consumers = append(consumers, &consumerInterceptor{endpoint: endpoint, group: groupID})
	clone.Consumer.Interceptors = consumers
	return &clone
}

// ownsInterceptors reports whether conf's OpenTelemetry interceptors were
// built by configForClient for conf itself and for endpoint. A config copied
// from another one fails the first check. client.Config() of a live client
// passes it, so a second client on another cluster fails the second one
// instead of recording the first cluster's server.address.
func ownsInterceptors(conf *sarama.Config, endpoint string) bool {
	for _, in := range conf.Producer.Interceptors {
		if p, ok := in.(*producerInterceptor); ok && p.owner == conf && p.endpoint == endpoint {
			return true
		}
	}
	return false
}

func newProducerInterceptor(endpoint string, conf *sarama.Config) *producerInterceptor {
	return &producerInterceptor{
		owner:            conf,
		endpoint:         endpoint,
		headersSupported: conf.Version.IsAtLeast(sarama.V0_11_0_0),
		// Without acknowledgments the broker returns no offset, and an
		// idempotent producer's duplicate batch is acknowledged without one.
		offsetKnown: conf.Producer.RequiredAcks != sarama.NoResponse && !conf.Producer.Idempotent,
	}
}

// brokerEndpoint returns the first configured broker address, if any.
func brokerEndpoint(brokers []string) string {
	if len(brokers) == 0 {
		return ""
	}
	return brokers[0]
}

// -----------------------------------------------------------------------------
// Producer: parent context
// -----------------------------------------------------------------------------

// callerParents maps a *ProducerMessage handed to SyncProducer.SendMessage(s)
// to the span active on the caller's goroutine. OnSend runs on sarama's
// dispatcher goroutine, which knows nothing about the caller, so the caller's
// span is captured here and taken by OnSend.
//
//nolint:gochecknoglobals // shared by the caller-goroutine hooks and OnSend
var callerParents sync.Map // *sarama.ProducerMessage -> trace.Span

// syncSend is what a SendMessage(s) before hook passes to its after hook.
type syncSend struct {
	msgs []*sarama.ProducerMessage
}

func captureCallerParent(ictx hook.HookContext, msgs ...*sarama.ProducerMessage) {
	if !enabled() {
		return
	}
	span := runtime.GetSpanFromGLS()
	if span == nil || !span.SpanContext().IsValid() {
		return
	}
	stored := make([]*sarama.ProducerMessage, 0, len(msgs))
	for _, msg := range msgs {
		if msg == nil {
			continue
		}
		callerParents.Store(msg, span)
		stored = append(stored, msg)
	}
	ictx.SetData(syncSend{msgs: stored})
}

// dropCallerParents removes entries OnSend did not take, for example when the
// message was rejected before it reached the dispatcher.
func dropCallerParents(ictx hook.HookContext) {
	s, ok := ictx.GetData().(syncSend)
	if !ok {
		return
	}
	for _, msg := range s.msgs {
		callerParents.Delete(msg)
	}
}

// BeforeSendMessage captures the caller's active span for (*syncProducer).SendMessage.
func BeforeSendMessage(ictx hook.HookContext, _ any, msg *sarama.ProducerMessage) {
	captureCallerParent(ictx, msg)
}

// AfterSendMessage drops a captured parent that OnSend did not take.
func AfterSendMessage(ictx hook.HookContext, _ int32, _ int64, _ error) {
	dropCallerParents(ictx)
}

// BeforeSendMessages captures the caller's active span for (*syncProducer).SendMessages.
func BeforeSendMessages(ictx hook.HookContext, _ any, msgs []*sarama.ProducerMessage) {
	captureCallerParent(ictx, msgs...)
}

// AfterSendMessages drops captured parents that OnSend did not take.
func AfterSendMessages(ictx hook.HookContext, _ error) {
	dropCallerParents(ictx)
}

// producerParent returns the parent for a producer span, in this order: a
// context.Context with a span in ProducerMessage.Metadata, the span captured on
// the SyncProducer caller's goroutine, or no parent. The dispatcher goroutine's
// goroutine-local span (an earlier in-flight send) is never used: without an
// explicit parent the span is a new root.
func producerParent(msg *sarama.ProducerMessage) (context.Context, []trace.SpanStartOption) {
	base := context.Background()
	if ctx, ok := msg.Metadata.(context.Context); ok && ctx != nil {
		base = ctx
	}
	caller, _ := callerParents.LoadAndDelete(msg)
	if runtime.SpanFromContextWithoutGLS(base).SpanContext().IsValid() {
		return base, nil
	}
	if span, ok := caller.(trace.Span); ok {
		return trace.ContextWithSpan(base, span), nil
	}
	return runtime.WithoutGLSFallback(base), []trace.SpanStartOption{trace.WithNewRoot()}
}

// -----------------------------------------------------------------------------
// Producer: interceptor and completion hooks
// -----------------------------------------------------------------------------

// producerInterceptor implements sarama.ProducerInterceptor. It opens a
// producer span when a message is first dispatched and injects the trace
// context into the message headers. The span is ended by the
// returnSuccesses/returnError(s) hooks, not here.
type producerInterceptor struct {
	// owner is the private *Config this interceptor was built for. A copy of
	// that config carries the interceptor along but does not own it.
	owner    *sarama.Config
	endpoint string
	// headersSupported records whether the configured Kafka protocol version
	// can carry record headers (Kafka >= 0.11). sarama rejects messages with
	// non-nil headers on older versions.
	headersSupported bool
	// offsetKnown records whether a successful send reports the record's
	// offset in ProducerMessage.Offset.
	offsetKnown bool
}

// openSend is a producer span waiting for its broker result.
type openSend struct {
	span        trace.Span
	offsetKnown bool
}

// firstDispatchFunc reports whether msg is leaving the dispatcher for the
// first time (msg.retries == 0 && msg.flags == 0). It is registered by
// first_dispatch.go, which otelc adds to package sarama. nil means that file is
// absent, as in this module's uninstrumented unit tests.
//
//nolint:gochecknoglobals // set through go:linkname, see registerFirstDispatchFunc
var firstDispatchFunc func(*sarama.ProducerMessage) bool

// registerFirstDispatchFunc is called through go:linkname by first_dispatch.go.
func registerFirstDispatchFunc(f func(*sarama.ProducerMessage) bool) {
	firstDispatchFunc = f
}

// producerSpans holds the open producer span per message. It is keyed by the
// message pointer, not stored in ProducerMessage.Metadata, so the application
// sees its own Metadata unchanged on the Successes/Errors channels.
//
//nolint:gochecknoglobals // shared by OnSend and the result hooks
var producerSpans sync.Map // *sarama.ProducerMessage -> openSend

func (p *producerInterceptor) OnSend(msg *sarama.ProducerMessage) {
	if msg == nil {
		return
	}

	// sarama re-runs the producer interceptors at every retry level of the same
	// message, and its internal fin control messages pass through the same
	// loop. Only the first dispatch may start a span and inject headers.
	if firstDispatchFunc != nil {
		if !firstDispatchFunc(msg) {
			return
		}
	} else if _, open := producerSpans.Load(msg); open {
		return
	}

	parent, opts := producerParent(msg)
	req := semconv.KafkaRequest{
		Endpoint:        p.endpoint,
		Destination:     msg.Topic,
		Operation:       semconv.KafkaOperationSend,
		MessageKey:      semconv.KafkaMessageKey(encodeKey(msg.Key)),
		MessageBodySize: encodeSize(msg.Value),
	}
	opts = append(opts,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(semconv.KafkaRequestTraceAttrs(req)...),
	)
	spanCtx, span := tracer().Start(parent, spanName(msg.Topic, semconv.KafkaOperationSend), opts...)
	producerSpans.Store(msg, openSend{span: span, offsetKnown: p.offsetKnown})

	if p.headersSupported {
		// A forwarded message still carries the previous hop's propagation
		// headers. Inject only writes the fields the new context has, so a
		// stale tracestate would otherwise travel with this send's traceparent.
		// Fields allocates, so messages without headers skip it.
		prop := propagator()
		if len(msg.Headers) > 0 {
			fields := prop.Fields()
			msg.Headers = slices.DeleteFunc(msg.Headers, func(h sarama.RecordHeader) bool {
				return slices.Contains(fields, string(h.Key))
			})
		}
		prop.Inject(spanCtx, recordHeaderCarrier{headers: &msg.Headers})
	}
}

// endProducerSpan ends and removes the open span for msg. LoadAndDelete makes
// it idempotent: returnError and returnErrors call each other in directions
// that differ across sarama releases. On success the partition and offset the
// broker assigned are added, so the send can be matched to the record a
// consumer reads.
func endProducerSpan(msg *sarama.ProducerMessage, err error) {
	if msg == nil {
		return
	}
	v, loaded := producerSpans.LoadAndDelete(msg)
	if !loaded {
		return
	}
	send, ok := v.(openSend)
	if !ok {
		return
	}
	span := send.span
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(otelsemconv.ErrorType(err))
	} else {
		span.SetAttributes(otelsemconv.MessagingDestinationPartitionID(strconv.Itoa(int(msg.Partition))))
		if send.offsetKnown {
			span.SetAttributes(otelsemconv.MessagingKafkaOffsetKey.Int64(msg.Offset))
		}
	}
	span.End()
}

// BeforeReturnSuccesses ends the producer spans of a batch the broker
// acknowledged. It runs for sync and async producers, whatever
// Producer.Return.Successes is set to.
func BeforeReturnSuccesses(_ hook.HookContext, _ any, batch []*sarama.ProducerMessage) {
	for _, msg := range batch {
		endProducerSpan(msg, nil)
	}
}

// BeforeReturnErrors ends the producer spans of a failed batch with err.
func BeforeReturnErrors(_ hook.HookContext, _ any, batch []*sarama.ProducerMessage, err error) {
	for _, msg := range batch {
		endProducerSpan(msg, err)
	}
}

// BeforeReturnError ends the producer span of a single failed message.
func BeforeReturnError(_ hook.HookContext, _ any, msg *sarama.ProducerMessage, err error) {
	endProducerSpan(msg, err)
}

// encodeKey returns the message key bytes, or nil when the key is nil or fails
// to encode.
func encodeKey(key sarama.Encoder) []byte {
	if key == nil {
		return nil
	}
	b, err := key.Encode()
	if err != nil {
		return nil
	}
	return b
}

// encodeSize returns the encoded size of value, or 0 when it is nil.
func encodeSize(value sarama.Encoder) int {
	if value == nil {
		return 0
	}
	return value.Length()
}

// -----------------------------------------------------------------------------
// Consumer
// -----------------------------------------------------------------------------

// consumerInterceptor implements sarama.ConsumerInterceptor. It records one
// receive span per message delivered to a partition consumer, parented on the
// trace context extracted from the record headers.
type consumerInterceptor struct {
	endpoint string
	// group is the consumer group name; empty for a plain partition consumer.
	group string
	// intercepted holds every message this interceptor has seen that is still
	// in memory. When a consumer is slower than Consumer.MaxProcessingTime,
	// sarama runs the interceptors again on the message it was blocked on
	// (consumer.go, responseFeeder), which would otherwise record a second
	// receive span. The check is per message, not per partition: consumers
	// sharing one client on one partition interleave their messages, and the
	// re-run message is then not the last one seen on that partition.
	intercepted sync.Map // weak.Pointer[sarama.ConsumerMessage] -> struct{}
}

// seenBefore reports whether msg was intercepted before, and records it
// otherwise. The key is a weak pointer, so the check never keeps a message in
// memory, and the entry is deleted once the message is collected.
func (c *consumerInterceptor) seenBefore(msg *sarama.ConsumerMessage) bool {
	ptr := weak.Make(msg)
	if _, loaded := c.intercepted.LoadOrStore(ptr, struct{}{}); loaded {
		return true
	}
	goruntime.AddCleanup(msg, c.forget, ptr)
	return false
}

func (c *consumerInterceptor) forget(ptr weak.Pointer[sarama.ConsumerMessage]) {
	c.intercepted.Delete(ptr)
}

func (c *consumerInterceptor) OnConsume(msg *sarama.ConsumerMessage) {
	if msg == nil || c.seenBefore(msg) {
		return
	}
	// Extract onto a context that never falls back to the goroutine-local
	// span: a message without trace headers starts a new trace instead of
	// joining whatever span created the consumer goroutine.
	parent := propagator().Extract(runtime.WithoutGLSFallback(context.Background()),
		recordHeaderListCarrier{headers: msg.Headers})

	req := semconv.KafkaRequest{
		Endpoint:        c.endpoint,
		Destination:     msg.Topic,
		Operation:       semconv.KafkaOperationReceive,
		MessageKey:      semconv.KafkaMessageKey(msg.Key),
		MessageBodySize: len(msg.Value),
		Partition:       int(msg.Partition),
		HasPartition:    true,
		Offset:          msg.Offset,
		HasOffset:       true,
		ConsumerGroup:   c.group,
	}
	_, span := tracer().Start(parent, spanName(msg.Topic, semconv.KafkaOperationReceive),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(semconv.KafkaRequestTraceAttrs(req)...),
	)
	span.End()
}

// spanName returns "{topic} {operation}", or the operation alone without a
// topic.
func spanName(topic string, op semconv.KafkaOperation) string {
	if topic == "" {
		return string(op)
	}
	return topic + " " + string(op)
}

// -----------------------------------------------------------------------------
// Header carriers
// -----------------------------------------------------------------------------

// recordHeaderCarrier adapts producer record headers to a TextMapCarrier. It
// holds a pointer so Set can grow the message's header slice.
type recordHeaderCarrier struct {
	headers *[]sarama.RecordHeader
}

func (c recordHeaderCarrier) Get(key string) string {
	for _, h := range *c.headers {
		if string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

func (c recordHeaderCarrier) Set(key, value string) {
	for i := range *c.headers {
		if string((*c.headers)[i].Key) == key {
			(*c.headers)[i].Value = []byte(value)
			return
		}
	}
	*c.headers = append(*c.headers, sarama.RecordHeader{Key: []byte(key), Value: []byte(value)})
}

func (c recordHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(*c.headers))
	for _, h := range *c.headers {
		keys = append(keys, string(h.Key))
	}
	return keys
}

// recordHeaderListCarrier adapts consumer record headers to a TextMapCarrier.
// The consumer side only extracts, so Set does nothing.
type recordHeaderListCarrier struct {
	headers []*sarama.RecordHeader
}

func (c recordHeaderListCarrier) Get(key string) string {
	for _, h := range c.headers {
		if h != nil && string(h.Key) == key {
			return string(h.Value)
		}
	}
	return ""
}

func (recordHeaderListCarrier) Set(string, string) {}

func (c recordHeaderListCarrier) Keys() []string {
	keys := make([]string, 0, len(c.headers))
	for _, h := range c.headers {
		if h != nil {
			keys = append(keys, string(h.Key))
		}
	}
	return keys
}
