// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package amqp091

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.opentelemetry.io/otelc/pkg/hook"
	"go.opentelemetry.io/otelc/pkg/hook/hooktest"

	amqprop "go.opentelemetry.io/otelc-contrib/instrumentation/github.com/rabbitmq/amqp091-go/otelcamqp091/internal/propagation"
	"go.opentelemetry.io/otelc-contrib/pkg/runtime"
)

func setupTest(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "amqp")

	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))

	initOnce.Do(func() {})
	tracer = tp.Tracer("test")
	propagator = propagation.TraceContext{}

	t.Cleanup(func() {
		_ = tp.Shutdown(context.Background())
		initOnce = sync.Once{}
		tracer = nil
		propagator = nil
	})
	return sr
}

func spanAttrs(span sdktrace.ReadOnlySpan) map[string]any {
	m := make(map[string]any)
	for _, a := range span.Attributes() {
		m[string(a.Key)] = a.Value.AsInterface()
	}
	return m
}

func TestAmqpEnabler(t *testing.T) {
	tests := []struct {
		name     string
		setupEnv func(t *testing.T)
		want     bool
	}{
		{
			name: "enabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "amqp")
			},
			want: true,
		},
		{
			name: "disabled explicitly",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "amqp")
			},
			want: false,
		},
		{
			name: "not in enabled list",
			setupEnv: func(t *testing.T) {
				t.Setenv("OTEL_GO_ENABLED_INSTRUMENTATIONS", "nethttp")
			},
			want: false,
		},
		{
			name:     "default enabled when no env set",
			setupEnv: func(t *testing.T) {},
			want:     true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupEnv(t)
			assert.Equal(t, tt.want, enabler.Enable())
		})
	}
}

func TestBeforeAfterPublish_InjectsHeadersAndEndsSpan(t *testing.T) {
	sr := setupTest(t)

	msg := amqp.Publishing{Body: []byte("hello")}
	ictx := hooktest.NewMockHookContext((*amqp.Channel)(nil), "orders", "order.created", false, false, msg)
	BeforePublishWithDeferredConfirm(ictx, nil, "orders", "order.created", false, false, msg)

	written, ok := ictx.GetParam(publishMsgIndex).(amqp.Publishing)
	require.True(t, ok)
	require.NotEmpty(t, amqprop.NewTableCarrier(&written.Headers).Get("traceparent"))

	AfterPublishWithDeferredConfirm(ictx, nil, nil)
	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "orders send", spans[0].Name())
	require.Equal(t, trace.SpanKindProducer, spans[0].SpanKind())
	require.Equal(t, codes.Unset, spans[0].Status().Code)
	attrs := spanAttrs(spans[0])
	require.Equal(t, "rabbitmq", attrs["messaging.system"])
	require.Equal(t, "send", attrs["messaging.operation.name"])
	require.Equal(t, "send", attrs["messaging.operation.type"])
	require.Equal(t, "orders", attrs["messaging.destination.name"])
	require.Equal(t, "order.created", attrs["messaging.rabbitmq.destination.routing_key"])
	_, hasAddr := attrs["server.address"]
	require.False(t, hasAddr, "server.address is not available at the hook")
	require.NotContains(t, attrs, "error.type")
}

// A forwarded message carries the previous hop's trace headers. The publish
// must replace all of them, not leave the old trace's tracestate next to its
// own traceparent.
func TestBeforePublish_ReplacesForwardedTraceHeaders(t *testing.T) {
	sr := setupTest(t)

	msg := amqp.Publishing{Body: []byte("hello"), Headers: amqp.Table{
		"app":         "x",
		"traceparent": "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		"tracestate":  "vendor=old-hop",
	}}
	ictx := hooktest.NewMockHookContext((*amqp.Channel)(nil), "orders", "k", false, false, msg)
	BeforePublishWithDeferredConfirm(ictx, nil, "orders", "k", false, false, msg)

	written, ok := ictx.GetParam(publishMsgIndex).(amqp.Publishing)
	require.True(t, ok)
	spans := sr.Started()
	require.Len(t, spans, 1)
	hc := amqprop.NewTableCarrier(&written.Headers)
	assert.Contains(t, hc.Get("traceparent"), spans[0].SpanContext().SpanID().String())
	assert.NotContains(t, written.Headers, "tracestate", "the previous hop's tracestate must not survive")
	assert.Equal(t, "x", hc.Get("app"), "other headers must be kept")
	assert.Equal(t, "vendor=old-hop", msg.Headers["tracestate"], "caller's table unchanged")
}

func TestAfterPublish_RecordsError(t *testing.T) {
	sr := setupTest(t)

	msg := amqp.Publishing{Body: []byte("hello")}
	ictx := hooktest.NewMockHookContext((*amqp.Channel)(nil), "", "orders", false, false, msg)
	BeforePublishWithDeferredConfirm(ictx, nil, "", "orders", false, false, msg)
	AfterPublishWithDeferredConfirm(ictx, nil, amqp.ErrClosed)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "(default) send", spans[0].Name())
	require.Equal(t, codes.Error, spans[0].Status().Code)
	require.Equal(t, "*amqp091.Error", spanAttrs(spans[0])["error.type"])
}

func TestPublish_DisabledSkipsSpan(t *testing.T) {
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "amqp")
	sr := setupTest(t)
	t.Setenv("OTEL_GO_DISABLED_INSTRUMENTATIONS", "amqp")

	msg := amqp.Publishing{Body: []byte("hello")}
	ictx := hooktest.NewMockHookContext((*amqp.Channel)(nil), "orders", "k", false, false, msg)
	BeforePublishWithDeferredConfirm(ictx, nil, "orders", "k", false, false, msg)
	AfterPublishWithDeferredConfirm(ictx, nil, nil)
	require.Empty(t, sr.Ended())
}

type stubAck struct {
	ackErr error
}

func (s stubAck) Ack(uint64, bool) error { return s.ackErr }

func (s stubAck) Nack(uint64, bool, bool) error { return s.ackErr }

func (s stubAck) Reject(uint64, bool) error { return s.ackErr }

func TestWrapDeliveries_ProcessEndsOnAck(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", false, in)
	in <- amqp.Delivery{
		Acknowledger: stubAck{},
		DeliveryTag:  1,
		RoutingKey:   "order.created",
		Body:         []byte("hi"),
	}

	d := <-out
	require.Empty(t, sr.Ended(), "process span must stay open until Ack")
	require.NoError(t, d.Ack(false))
	close(in)
	_, ok := <-out
	require.False(t, ok)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "orders process", spans[0].Name())
	require.Equal(t, trace.SpanKindConsumer, spans[0].SpanKind())
	require.Equal(t, codes.Unset, spans[0].Status().Code)
	attrs := spanAttrs(spans[0])
	require.Equal(t, "process", attrs["messaging.operation.type"])
	require.Equal(t, "orders", attrs["messaging.destination.subscription.name"])
}

func TestWrapDeliveries_AutoAckEndsImmediately(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", true, in)
	in <- amqp.Delivery{Acknowledger: stubAck{}, Body: []byte("hi")}
	close(in)
	<-out
	_, ok := <-out
	require.False(t, ok)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "orders receive", spans[0].Name())
	require.Equal(t, "receive", spanAttrs(spans[0])["messaging.operation.type"])
}

func TestWrapDeliveries_NackEndsUnset(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", false, in)
	in <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}
	d := <-out
	require.NoError(t, d.Nack(false, false))
	close(in)
	<-out

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Unset, spans[0].Status().Code)
}

func TestWrapDeliveries_ClosedChannelEndsLeftover(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", false, in)
	in <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}
	close(in)
	<-out
	_, ok := <-out
	require.False(t, ok)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Unset, spans[0].Status().Code)
}

func TestAfterConsume_WrapsChannel(t *testing.T) {
	setupTest(t)

	in := make(chan amqp.Delivery)
	close(in)
	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{queue: "orders", autoAck: true})
	AfterConsume(ictx, in, nil)
	wrapped, ok := ictx.GetReturnVal(0).(<-chan amqp.Delivery)
	require.True(t, ok)
	_, open := <-wrapped
	require.False(t, open)
}

func TestAfterGet_WrapsDelivery(t *testing.T) {
	sr := setupTest(t)

	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{queue: "orders", autoAck: false})
	msg := amqp.Delivery{Acknowledger: stubAck{}, Body: []byte("hi")}
	AfterGet(ictx, msg, true, nil)
	got, ok := ictx.GetReturnVal(0).(amqp.Delivery)
	require.True(t, ok)
	require.NoError(t, got.Ack(false))
	require.Len(t, sr.Ended(), 1)
}

func TestAfterConsume_ErrorSkipsWrap(t *testing.T) {
	setupTest(t)

	in := make(chan amqp.Delivery)
	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{queue: "orders", autoAck: true})
	AfterConsume(ictx, in, errors.New("consume failed"))
	require.Nil(t, ictx.GetReturnVal(0))
}

func TestAfterGet_EmptyQueueSkips(t *testing.T) {
	setupTest(t)

	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{queue: "orders", autoAck: false})
	AfterGet(ictx, amqp.Delivery{}, false, nil)
	require.Nil(t, ictx.GetReturnVal(0))
}

func TestBeforeConsumeWithContext_StoresQueue(t *testing.T) {
	setupTest(t)

	ictx := hooktest.NewMockHookContext()
	BeforeConsumeWithContext(ictx, nil, context.Background(), "orders", "", false, false, false, false, nil)
	data, ok := ictx.GetData().(*consumeData)
	require.True(t, ok)
	require.Equal(t, "orders", data.queue)
	require.False(t, data.autoAck)
}

func TestWrapDeliveries_RejectEndsUnset(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", false, in)
	in <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}
	d := <-out
	require.NoError(t, d.Reject(false))
	close(in)
	<-out

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Unset, spans[0].Status().Code)
}

func TestAfterPublish_NoBeforeIsNoop(t *testing.T) {
	sr := setupTest(t)
	AfterPublishWithDeferredConfirm(hooktest.NewMockHookContext(), nil, errors.New("unused"))
	require.Empty(t, sr.Ended())
}

func TestPublishLinksToConsumeViaHeaders(t *testing.T) {
	sr := setupTest(t)

	msg := amqp.Publishing{Body: []byte("hello")}
	pub := hooktest.NewMockHookContext((*amqp.Channel)(nil), "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(pub, nil, "ex", "rk", false, false, msg)
	injected := pub.GetParam(publishMsgIndex).(amqp.Publishing)
	AfterPublishWithDeferredConfirm(pub, nil, nil)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", true, in)
	in <- amqp.Delivery{Headers: injected.Headers, Body: msg.Body}
	close(in)
	<-out
	_, open := <-out
	require.False(t, open)

	spans := sr.Ended()
	require.Len(t, spans, 2)
	require.Equal(t, spans[0].SpanContext().TraceID(), spans[1].SpanContext().TraceID())
	require.Equal(t, spans[0].SpanContext().SpanID(), spans[1].Parent().SpanID())
}

func TestPublish_DoesNotMutateCallerHeaders(t *testing.T) {
	setupTest(t)

	orig := amqp.Table{"x-custom": "1"}
	msg := amqp.Publishing{Headers: orig, Body: []byte("hello")}
	ictx := hooktest.NewMockHookContext((*amqp.Channel)(nil), "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(ictx, nil, "ex", "rk", false, false, msg)

	_, hasTrace := orig["traceparent"]
	require.False(t, hasTrace, "caller Headers must stay unchanged")
	require.Equal(t, "1", orig["x-custom"])

	written, ok := ictx.GetParam(publishMsgIndex).(amqp.Publishing)
	require.True(t, ok)
	require.NotEmpty(t, amqprop.NewTableCarrier(&written.Headers).Get("traceparent"))
	require.Equal(t, "1", written.Headers["x-custom"])
}

func TestPublishWithDeferredConfirmWithContext_UsesAPIParent(t *testing.T) {
	sr := setupTest(t)

	ctx, parent := tracer.Start(context.Background(), "handler")
	ch := &amqp.Channel{}
	msg := amqp.Publishing{Body: []byte("hello")}
	BeforePublishWithDeferredConfirmWithContext(hooktest.NewMockHookContext(), ch, ctx, "ex", "rk", false, false, msg)

	pub := hooktest.NewMockHookContext(ch, "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(pub, ch, "ex", "rk", false, false, msg)
	AfterPublishWithDeferredConfirm(pub, nil, nil)
	parent.End()

	var send sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "ex send" {
			send = s
			break
		}
	}
	require.NotNil(t, send)
	require.Equal(t, parent.SpanContext().SpanID(), send.Parent().SpanID())
}

func TestPublishWithContext_UsesAPIParent(t *testing.T) {
	sr := setupTest(t)

	ctx, parent := tracer.Start(context.Background(), "handler")
	ch := &amqp.Channel{}
	msg := amqp.Publishing{Body: []byte("hello")}
	BeforePublishWithContext(hooktest.NewMockHookContext(), ch, ctx, "ex", "rk", false, false, msg)

	pub := hooktest.NewMockHookContext(ch, "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(pub, ch, "ex", "rk", false, false, msg)
	AfterPublishWithDeferredConfirm(pub, nil, nil)
	parent.End()

	var send sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "ex send" {
			send = s
			break
		}
	}
	require.NotNil(t, send)
	require.Equal(t, parent.SpanContext().SpanID(), send.Parent().SpanID())
}

func TestChannelAck_EndsProcessSpan(t *testing.T) {
	sr := setupTest(t)

	ch := &amqp.Channel{}
	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{ch: ch, queue: "orders", autoAck: false})
	AfterGet(ictx, amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 7, Body: []byte("hi")}, true, nil)
	require.Empty(t, sr.Ended(), "process span must stay open until Channel.Ack")

	ack := hooktest.NewMockHookContext()
	BeforeAck(ack, ch, 7, false)
	AfterAck(ack, nil)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, "orders process", spans[0].Name())
	require.Equal(t, codes.Unset, spans[0].Status().Code)
}

func TestChannelAck_MultipleEndsOlderTags(t *testing.T) {
	sr := setupTest(t)

	ch := &amqp.Channel{}
	for _, tag := range []uint64{1, 2} {
		ictx := hooktest.NewMockHookContext()
		ictx.SetData(&consumeData{ch: ch, queue: "orders", autoAck: false})
		AfterGet(ictx, amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: tag}, true, nil)
	}
	require.Empty(t, sr.Ended())

	ack := hooktest.NewMockHookContext()
	BeforeAck(ack, ch, 2, true)
	AfterAck(ack, nil)
	require.Len(t, sr.Ended(), 2)
}

func TestWrapDeliveries_NackErrorSetsStatus(t *testing.T) {
	sr := setupTest(t)

	in := make(chan amqp.Delivery, 1)
	out := wrapDeliveries(nil, "orders", false, in)
	in <- amqp.Delivery{Acknowledger: stubAck{ackErr: errors.New("channel closed")}, DeliveryTag: 1}
	d := <-out
	require.Error(t, d.Nack(false, false))
	close(in)
	<-out

	spans := sr.Ended()
	require.Len(t, spans, 1)
	require.Equal(t, codes.Error, spans[0].Status().Code)
	require.Equal(t, "*errors.errorString", spanAttrs(spans[0])["error.type"])
}

// pendingTags returns the delivery tags p still holds, in ascending order.
func pendingTags(p *pendingAcks) []uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.acks))
}

func TestChannelSettle_RemovesFromConsumer(t *testing.T) {
	tests := map[string]struct {
		settle   func(ictx hook.HookContext, ch *amqp.Channel)
		wantLeft []uint64
	}{
		"ack": {
			settle: func(ictx hook.HookContext, ch *amqp.Channel) {
				BeforeAck(ictx, ch, 2, false)
				AfterAck(ictx, nil)
			},
			wantLeft: []uint64{1, 3},
		},
		"ack multiple": {
			settle: func(ictx hook.HookContext, ch *amqp.Channel) {
				BeforeAck(ictx, ch, 2, true)
				AfterAck(ictx, nil)
			},
			wantLeft: []uint64{3},
		},
		"nack": {
			settle: func(ictx hook.HookContext, ch *amqp.Channel) {
				BeforeNack(ictx, ch, 2, false, false)
				AfterNack(ictx, nil)
			},
			wantLeft: []uint64{1, 3},
		},
		"nack multiple": {
			settle: func(ictx hook.HookContext, ch *amqp.Channel) {
				BeforeNack(ictx, ch, 2, true, false)
				AfterNack(ictx, nil)
			},
			wantLeft: []uint64{3},
		},
		"reject": {
			settle: func(ictx hook.HookContext, ch *amqp.Channel) {
				BeforeReject(ictx, ch, 2, false)
				AfterReject(ictx, nil)
			},
			wantLeft: []uint64{1, 3},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			sr := setupTest(t)

			ch := &amqp.Channel{}
			in := make(chan amqp.Delivery)
			out := wrapDeliveries(ch, "orders", false, in)
			var consumer *pendingAcks
			for _, tag := range []uint64{1, 2, 3} {
				in <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: tag}
				consumer = (<-out).Acknowledger.(*settlingAcknowledger).local
			}
			require.Equal(t, []uint64{1, 2, 3}, pendingTags(consumer))

			tt.settle(hooktest.NewMockHookContext(), ch)
			require.Equal(t, tt.wantLeft, pendingTags(consumer))
			require.Equal(t, tt.wantLeft, pendingTags(acksFor(ch)))
			require.Len(t, sr.Ended(), 3-len(tt.wantLeft))

			// Closing the stream ends the rest, each span once.
			close(in)
			<-out
			require.Len(t, sr.Ended(), 3)
		})
	}
}

// Ack(true) covers the whole channel, so it also settles deliveries that
// another consumer on the channel received.
func TestDeliveryAck_MultipleRemovesFromOtherConsumer(t *testing.T) {
	sr := setupTest(t)

	ch := &amqp.Channel{}
	inA, inB := make(chan amqp.Delivery), make(chan amqp.Delivery)
	outA := wrapDeliveries(ch, "orders", false, inA)
	outB := wrapDeliveries(ch, "invoices", false, inB)

	inB <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}
	b := (<-outB).Acknowledger.(*settlingAcknowledger).local
	inA <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 2}
	dA := <-outA
	a := dA.Acknowledger.(*settlingAcknowledger).local
	inB <- amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 3}
	<-outB
	require.Equal(t, []uint64{2}, pendingTags(a))
	require.Equal(t, []uint64{1, 3}, pendingTags(b))

	require.NoError(t, dA.Ack(true))
	require.Empty(t, pendingTags(a))
	require.Equal(t, []uint64{3}, pendingTags(b))
	require.Equal(t, []uint64{3}, pendingTags(acksFor(ch)))
	require.Len(t, sr.Ended(), 2)

	close(inA)
	close(inB)
	<-outA
	<-outB
	require.Len(t, sr.Ended(), 3)
}

func TestPendingAcksRemove_KeepsNewerDeliveryWithSameTag(t *testing.T) {
	var p pendingAcks
	older := &settlingAcknowledger{tag: 1}
	newer := &settlingAcknowledger{tag: 1}
	p.add(1, older)
	p.add(1, newer)

	p.remove(older)
	require.Equal(t, []uint64{1}, pendingTags(&p))
	p.remove(newer)
	require.Empty(t, pendingTags(&p))
}

func TestBeforeGet_StoresChannel(t *testing.T) {
	setupTest(t)

	ch := &amqp.Channel{}
	ictx := hooktest.NewMockHookContext()
	BeforeGet(ictx, ch, "orders", false)
	data, ok := ictx.GetData().(*consumeData)
	require.True(t, ok)
	require.Equal(t, ch, data.ch)
	require.Equal(t, "orders", data.queue)
}

func TestShutdown_RemovesChannelMapEntries(t *testing.T) {
	setupTest(t)

	ch := &amqp.Channel{}
	stashPublishParent(context.Background(), ch)
	_ = acksFor(ch)

	_, publishParentsOK := publishParents.Load(ch)
	_, channelAcksOK := channelAcks.Load(ch)
	require.True(t, publishParentsOK)
	require.True(t, channelAcksOK)

	ictx := hooktest.NewMockHookContext()
	BeforeShutdown(ictx, ch, nil)
	AfterShutdown(ictx)

	_, publishParentsOK = publishParents.Load(ch)
	_, channelAcksOK = channelAcks.Load(ch)
	require.False(t, publishParentsOK, "publishParents must not hold a closed channel forever")
	require.False(t, channelAcksOK, "channelAcks must not hold a closed channel forever")
}

func TestShutdown_EndsSpansStillAwaitingAck(t *testing.T) {
	sr := setupTest(t)

	ch := &amqp.Channel{}
	getCtx := hooktest.NewMockHookContext()
	getCtx.SetData(&consumeData{ch: ch, queue: "orders", autoAck: false})
	AfterGet(getCtx, amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}, true, nil)
	require.Empty(t, sr.Ended(), "process span must stay open until acked or the channel closes")

	ictx := hooktest.NewMockHookContext()
	BeforeShutdown(ictx, ch, nil)
	AfterShutdown(ictx)

	spans := sr.Ended()
	require.Len(t, spans, 1, "closing the channel must end spans left waiting on ack")
	require.Equal(t, "orders process", spans[0].Name())
}

func TestShutdown_NilChannelIsNoop(t *testing.T) {
	setupTest(t)
	require.NotPanics(t, func() {
		ictx := hooktest.NewMockHookContext()
		BeforeShutdown(ictx, nil, nil)
		AfterShutdown(ictx)
	})
}

func TestAfterShutdown_NoStashedChannelIsNoop(t *testing.T) {
	setupTest(t)
	require.NotPanics(t, func() {
		AfterShutdown(hooktest.NewMockHookContext())
	})
}

func TestShutdown_DoesNotAffectOtherChannels(t *testing.T) {
	sr := setupTest(t)

	closed := &amqp.Channel{}
	other := &amqp.Channel{}

	stashPublishParent(context.Background(), other)
	ictx := hooktest.NewMockHookContext()
	ictx.SetData(&consumeData{ch: other, queue: "orders", autoAck: false})
	AfterGet(ictx, amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}, true, nil)

	shutdownCtx := hooktest.NewMockHookContext()
	BeforeShutdown(shutdownCtx, closed, nil)
	AfterShutdown(shutdownCtx)

	require.Empty(t, sr.Ended(), "closing an unrelated channel must not end other channels' spans")
	_, ok := publishParents.Load(other)
	require.True(t, ok, "closing an unrelated channel must not remove other channels' entries")
}

// TestShutdown_DeliveryDuringTeardownIsStillCleanedUp guards against the race
// flagged in review: amqp091-go's Channel.Get selects on ch.rpc and ch.errors
// concurrently, so a response already in flight when shutdown starts can
// still complete successfully and call acksFor(ch) while shutdown is
// tearing the channel down. If cleanup ran in the before hook, this delivery
// would recreate the map entry right after it was deleted, leaking it again.
// Running cleanup in the after hook, once shutdown has actually finished,
// catches it regardless of when during teardown the delivery lands.
func TestShutdown_DeliveryDuringTeardownIsStillCleanedUp(t *testing.T) {
	sr := setupTest(t)
	ch := &amqp.Channel{}

	ictx := hooktest.NewMockHookContext()
	BeforeShutdown(ictx, ch, nil)

	// Simulates a Get response that was already in flight when shutdown
	// began, landing partway through teardown.
	getCtx := hooktest.NewMockHookContext()
	getCtx.SetData(&consumeData{ch: ch, queue: "orders", autoAck: false})
	AfterGet(getCtx, amqp.Delivery{Acknowledger: stubAck{}, DeliveryTag: 1}, true, nil)

	AfterShutdown(ictx)

	_, publishParentsOK := publishParents.Load(ch)
	_, channelAcksOK := channelAcks.Load(ch)
	require.False(t, publishParentsOK, "a delivery racing with shutdown must not leave the channel in publishParents")
	require.False(t, channelAcksOK, "a delivery racing with shutdown must not leave the channel in channelAcks")
	require.Len(t, sr.Ended(), 1, "a delivery racing with shutdown must still have its span ended, not leaked")
}

func TestPublishAfterCanceledPublishWithContext_DoesNotReuseItsParent(t *testing.T) {
	// The WithContext variants return ctx.Err() without publishing when ctx is
	// already done, so the inner PublishWithDeferredConfirm hook never runs.
	variants := map[string]func(ictx hook.HookContext, ch *amqp.Channel, ctx context.Context, msg amqp.Publishing){
		"PublishWithContext": func(ictx hook.HookContext, ch *amqp.Channel, ctx context.Context, msg amqp.Publishing) {
			BeforePublishWithContext(ictx, ch, ctx, "ex", "rk", false, false, msg)
			AfterPublishWithContext(ictx, ctx.Err())
		},
		"PublishWithDeferredConfirmWithContext": func(ictx hook.HookContext, ch *amqp.Channel, ctx context.Context, msg amqp.Publishing) {
			BeforePublishWithDeferredConfirmWithContext(ictx, ch, ctx, "ex", "rk", false, false, msg)
			AfterPublishWithDeferredConfirmWithContext(ictx, nil, ctx.Err())
		},
	}
	for name, canceledPublish := range variants {
		t.Run(name, func(t *testing.T) {
			sr := setupTest(t)

			ctx, stale := tracer.Start(context.Background(), "canceled request")
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			ch := &amqp.Channel{}
			msg := amqp.Publishing{Body: []byte("hello")}
			canceledPublish(hooktest.NewMockHookContext(), ch, ctx, msg)
			stale.End()

			// A later Publish without a context on the same channel has no parent.
			pub := hooktest.NewMockHookContext(ch, "ex", "rk", false, false, msg)
			BeforePublishWithDeferredConfirm(pub, ch, "ex", "rk", false, false, msg)
			AfterPublishWithDeferredConfirm(pub, nil, nil)

			var send sdktrace.ReadOnlySpan
			for _, s := range sr.Ended() {
				if s.Name() == "ex send" {
					send = s
				}
			}
			require.NotNil(t, send)
			require.False(t, send.Parent().IsValid(), "send span must not use the canceled call's span as parent")
		})
	}
}

func TestAfterPublishWithContext_KeepsALaterCallsParent(t *testing.T) {
	sr := setupTest(t)

	ch := &amqp.Channel{}
	msg := amqp.Publishing{Body: []byte("hello")}

	// Call A stashes its context and its inner hook takes it.
	ctxA, spanA := tracer.Start(context.Background(), "request A")
	a := hooktest.NewMockHookContext()
	BeforePublishWithContext(a, ch, ctxA, "ex", "rk", false, false, msg)
	pubA := hooktest.NewMockHookContext(ch, "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(pubA, ch, "ex", "rk", false, false, msg)

	// Call B stashes its context before A's after hooks run.
	ctxB, spanB := tracer.Start(context.Background(), "request B")
	b := hooktest.NewMockHookContext()
	BeforePublishWithContext(b, ch, ctxB, "ex", "rk", false, false, msg)

	AfterPublishWithDeferredConfirm(pubA, nil, nil)
	AfterPublishWithContext(a, nil)

	pubB := hooktest.NewMockHookContext(ch, "ex", "rk", false, false, msg)
	BeforePublishWithDeferredConfirm(pubB, ch, "ex", "rk", false, false, msg)
	AfterPublishWithDeferredConfirm(pubB, nil, nil)
	AfterPublishWithContext(b, nil)
	spanA.End()
	spanB.End()

	var parents []trace.SpanID
	for _, s := range sr.Ended() {
		if s.Name() == "ex send" {
			parents = append(parents, s.Parent().SpanID())
		}
	}
	require.Equal(t, []trace.SpanID{spanA.SpanContext().SpanID(), spanB.SpanContext().SpanID()}, parents)
	_, ok := publishParents.Load(ch)
	require.False(t, ok, "both calls must leave no stashed context behind")
}

func TestPublishWithContext_PreservesBaggageWithoutSpan(t *testing.T) {
	sr := setupTest(t)
	propagator = propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)

	member, err := baggage.NewMember("tenant", "acme")
	require.NoError(t, err)
	bag, err := baggage.New(member)
	require.NoError(t, err)
	ctx := baggage.ContextWithBaggage(context.Background(), bag)

	ch := &amqp.Channel{}
	msg := amqp.Publishing{Body: []byte("hello")}
	pubCtx := hooktest.NewMockHookContext()
	BeforePublishWithContext(pubCtx, ch, ctx, "orders", "k", false, false, msg)

	confirmCtx := hooktest.NewMockHookContext(ch, "orders", "k", false, false, msg)
	BeforePublishWithDeferredConfirm(confirmCtx, ch, "orders", "k", false, false, msg)

	written, ok := confirmCtx.GetParam(publishMsgIndex).(amqp.Publishing)
	require.True(t, ok)
	carrier := amqprop.NewTableCarrier(&written.Headers)
	assert.Equal(t, "tenant=acme", carrier.Get("baggage"))
	assert.NotEmpty(t, carrier.Get("traceparent"))

	AfterPublishWithDeferredConfirm(confirmCtx, nil, nil)
	AfterPublishWithContext(pubCtx, nil)

	spans := sr.Ended()
	require.Len(t, spans, 1)
	assert.False(t, spans[0].Parent().IsValid(), "send span without parent span must be a root span")
}

func TestParentContext_GLSFallbackPreservesBaggageAndRespectsWithoutGLSFallback(t *testing.T) {
	sr := setupTest(t)

	_, glsSpan := tracer.Start(context.Background(), "gls-active")
	t.Cleanup(func() {
		glsSpan.End()
		runtime.RegisterSpanFromGLSFunc(func() trace.Span { return nil })
	})
	runtime.RegisterSpanFromGLSFunc(func() trace.Span { return glsSpan })

	member, err := baggage.NewMember("tenant", "acme")
	require.NoError(t, err)
	bag, err := baggage.New(member)
	require.NoError(t, err)
	bagCtx := baggage.ContextWithBaggage(context.Background(), bag)

	ch := &amqp.Channel{}

	// GLS fallback attaches the active GLS span onto base without dropping baggage.
	stashPublishParent(bagCtx, ch)
	got := parentContext(ch)
	assert.Equal(t, glsSpan.SpanContext().SpanID(), trace.SpanFromContext(got).SpanContext().SpanID())
	assert.Equal(t, "acme", baggage.FromContext(got).Member("tenant").Value())

	// WithoutGLSFallback blocks the GLS span while still preserving baggage.
	stashPublishParent(runtime.WithoutGLSFallback(bagCtx), ch)
	gotNoGLS := parentContext(ch)
	assert.False(t, trace.SpanFromContext(gotNoGLS).SpanContext().IsValid())
	assert.Equal(t, "acme", baggage.FromContext(gotNoGLS).Member("tenant").Value())

	require.Empty(t, sr.Ended())
}

func TestExtractContext_ExtractsTraceAndBaggage(t *testing.T) {
	setupTest(t)
	propagator = propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)

	const (
		traceID = "0af7651916cd43dd8448eb211c80319c"
		spanID  = "b7ad6b7169203331"
	)
	d := amqp.Delivery{
		Headers: amqp.Table{
			"traceparent": "00-" + traceID + "-" + spanID + "-01",
			"tracestate":  "vendor=v1",
			"baggage":     "tenant=acme",
		},
	}

	ctx := ExtractContext(d)
	sc := trace.SpanContextFromContext(ctx)
	require.True(t, sc.IsValid())
	assert.True(t, sc.IsRemote())
	assert.Equal(t, traceID, sc.TraceID().String())
	assert.Equal(t, spanID, sc.SpanID().String())
	assert.Equal(t, "v1", sc.TraceState().Get("vendor"))
	assert.Equal(t, "acme", baggage.FromContext(ctx).Member("tenant").Value())
	assert.True(t, runtime.IsGLSFallbackDisabled(ctx))
}

func TestExtractContext_NilHeadersDisablesGLSFallback(t *testing.T) {
	setupTest(t)

	ctx := ExtractContext(amqp.Delivery{})
	assert.False(t, trace.SpanContextFromContext(ctx).IsValid())
	assert.True(t, runtime.IsGLSFallbackDisabled(ctx))
}

// parentCtxSampler records the context each span is started with, so a test
// can check that the GLS fallback is disabled on it. Unit tests are not built
// with otelc, so the SpanFromContext hook that reads GLS is not woven in, and
// the span's parent alone cannot show the fallback is off.
type parentCtxSampler struct {
	mu   sync.Mutex
	ctxs []context.Context
}

func (s *parentCtxSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	s.mu.Lock()
	s.ctxs = append(s.ctxs, p.ParentContext)
	s.mu.Unlock()
	return sdktrace.AlwaysSample().ShouldSample(p)
}

func (*parentCtxSampler) Description() string { return "parentCtxSampler" }

func (s *parentCtxSampler) started() []context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]context.Context(nil), s.ctxs...)
}

// useParentCtxSampler points the package tracer at a provider that records
// span start contexts and exports to sr.
func useParentCtxSampler(t *testing.T, sr *tracetest.SpanRecorder) *parentCtxSampler {
	t.Helper()
	smp := &parentCtxSampler{}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(smp), sdktrace.WithSpanProcessor(sr))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	tracer = tp.Tracer("test")
	return smp
}

func TestDeliverySpan_DisablesGLSFallback(t *testing.T) {
	sr := setupTest(t)

	_, glsSpan := tracer.Start(context.Background(), "spawner")
	t.Cleanup(func() {
		glsSpan.End()
		runtime.RegisterSpanFromGLSFunc(func() trace.Span { return nil })
	})
	runtime.RegisterSpanFromGLSFunc(func() trace.Span { return glsSpan })

	smp := useParentCtxSampler(t, sr)

	// Consume: the delivery goroutine is spawned while glsSpan is open.
	in := make(chan amqp.Delivery, 1)
	in <- amqp.Delivery{Acknowledger: stubAck{}, Body: []byte("consume")}
	close(in)
	consumeCtx := hooktest.NewMockHookContext()
	consumeCtx.SetData(&consumeData{queue: "orders"})
	AfterConsume(consumeCtx, in, nil)
	wrapped, ok := consumeCtx.GetReturnVal(0).(<-chan amqp.Delivery)
	require.True(t, ok)
	d := <-wrapped
	require.NoError(t, d.Ack(false))

	// Get shares the delivery span path with Consume.
	getCtx := hooktest.NewMockHookContext()
	getCtx.SetData(&consumeData{queue: "orders"})
	AfterGet(getCtx, amqp.Delivery{Acknowledger: stubAck{}, Body: []byte("get")}, true, nil)
	got, ok := getCtx.GetReturnVal(0).(amqp.Delivery)
	require.True(t, ok)
	require.NoError(t, got.Ack(false))

	started := smp.started()
	require.Len(t, started, 2)
	for _, ctx := range started {
		assert.True(t, runtime.IsGLSFallbackDisabled(ctx), "a delivery span must not fall back to the GLS span")
	}
	spans := sr.Ended()
	require.Len(t, spans, 2)
	for _, s := range spans {
		assert.False(t, s.Parent().IsValid(), "a headerless delivery starts a new trace")
		assert.NotEqual(t, glsSpan.SpanContext().TraceID(), s.SpanContext().TraceID())
	}
}
