package main

// Like messaging.go, this file is the same in the four Service Bus services.

import (
	"context"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// What the propagator writes into the properties, it reads back: the same
// trace and span, marked remote, and the baggage.
func TestMessageCarrier(t *testing.T) {
	recordTelemetry(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "send")
	defer span.End()
	member, _ := baggage.NewMember("tenant", "test")
	bag, _ := baggage.New(member)
	ctx = baggage.ContextWithBaggage(ctx, bag)

	props := map[string]any{"other": 1}
	otel.GetTextMapPropagator().Inject(ctx, messageCarrier(props))
	if _, ok := props["traceparent"].(string); !ok {
		t.Fatalf("properties = %v, want a traceparent string", props)
	}

	got := otel.GetTextMapPropagator().Extract(context.Background(), messageCarrier(props))
	sc := trace.SpanContextFromContext(got)
	if sc.TraceID() != span.SpanContext().TraceID() || sc.SpanID() != span.SpanContext().SpanID() || !sc.IsRemote() {
		t.Errorf("extracted %v, want the remote context of %v", sc, span.SpanContext())
	}
	if v := baggage.FromContext(got).Member("tenant").Value(); v != "test" {
		t.Errorf("baggage tenant = %q, want test", v)
	}
	if keys := messageCarrier(props).Keys(); len(keys) != 3 {
		t.Errorf("Keys() = %v, want other, traceparent and baggage", keys)
	}
}

// The worker's span for a message is a consumer span under the sender's
// span. A message with no trace context starts a new trace.
func TestStartProcessSpan(t *testing.T) {
	spans, _ := recordTelemetry(t)
	_, producer := otel.Tracer("test").Start(context.Background(), "send order-events")
	props := map[string]any{}
	otel.GetTextMapPropagator().Inject(trace.ContextWithSpan(context.Background(), producer), messageCarrier(props))
	producer.End()

	msg := &azservicebus.ReceivedMessage{MessageID: "m1", DeliveryCount: 2, ApplicationProperties: props, Body: []byte(`{"type":"order.created"}`)}
	_, span := startProcessSpan(context.Background(), "order-events", msg)
	span.End()
	_, orphan := startProcessSpan(context.Background(), "order-events", &azservicebus.ReceivedMessage{MessageID: "m2"})
	orphan.End()

	got := spans.GetSpans()
	if len(got) != 3 {
		t.Fatalf("got %d spans, want 3", len(got))
	}
	process := got[1]
	if process.Name != "process order-events" || process.SpanKind != trace.SpanKindConsumer {
		t.Errorf("span %q, kind %s, want process order-events, consumer", process.Name, process.SpanKind)
	}
	if process.Parent.SpanID() != producer.SpanContext().SpanID() || process.SpanContext.TraceID() != producer.SpanContext().TraceID() {
		t.Errorf("process span's parent is %v, want the producer %v", process.Parent, producer.SpanContext())
	}
	want := map[attribute.Key]string{
		"messaging.system.name":      "azure.servicebus",
		"messaging.operation.type":   "process",
		"messaging.destination.name": "order-events",
		"messaging.message.id":       "m1",
	}
	for _, kv := range process.Attributes {
		if w, ok := want[kv.Key]; ok && kv.Value.Emit() != w {
			t.Errorf("%s = %s, want %s", kv.Key, kv.Value.Emit(), w)
		}
		delete(want, kv.Key)
		if kv.Value.Emit() == string(msg.Body) {
			t.Errorf("%s holds the message body", kv.Key)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing attributes %v", want)
	}
	if got[2].Parent.IsValid() || got[2].SpanContext.TraceID() == producer.SpanContext().TraceID() {
		t.Errorf("a message without trace context joined trace %s", got[2].SpanContext.TraceID())
	}
}

// sendTraced puts its producer span's context in the message, and marks the
// span failed when the send fails. Nothing listens on port 1.
func TestSendTraced(t *testing.T) {
	spans, _ := recordTelemetry(t)
	client, err := azservicebus.NewClientFromConnectionString("Endpoint=sb://127.0.0.1:1;SharedAccessKeyName=test;SharedAccessKey=test;UseDevelopmentEmulator=true;", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close(context.Background())
	sender, err := client.NewSender("order-events", nil)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	msg := &azservicebus.Message{Body: []byte(`{}`)}
	if err := sendTraced(ctx, sender, "order-events", msg); err == nil {
		t.Fatal("sendTraced succeeded with nothing listening")
	}

	got := spans.GetSpans()
	if len(got) != 1 {
		t.Fatalf("got %d spans, want 1", len(got))
	}
	s := got[0]
	if s.Name != "send order-events" || s.SpanKind != trace.SpanKindProducer || s.Status.Code != codes.Error {
		t.Errorf("span %q, kind %s, status %v, want send order-events, producer, error", s.Name, s.SpanKind, s.Status)
	}
	sent := trace.SpanContextFromContext(otel.GetTextMapPropagator().Extract(context.Background(), messageCarrier(msg.ApplicationProperties)))
	if sent.SpanID() != s.SpanContext.SpanID() {
		t.Errorf("message carries span %s, want the producer span %s", sent.SpanID(), s.SpanContext.SpanID())
	}
}
