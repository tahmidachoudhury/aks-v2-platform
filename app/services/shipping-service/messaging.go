package main

// This file is the same in the four Service Bus services: order, payment and
// shipping, which send, and the worker, which receives. Change every copy
// together: CI fails if they differ.

import (
	"context"

	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

// messageCarrier lets the propagator read and write the trace context, as
// traceparent, tracestate and baggage, in a message's application properties.
type messageCarrier map[string]any

func (c messageCarrier) Get(key string) string {
	v, _ := c[key].(string)
	return v
}

func (c messageCarrier) Set(key, value string) {
	c[key] = value
}

func (c messageCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}

// sendTraced sends msg to queue inside a producer span, with the span's
// context in the message, so the worker's span for it joins the same trace.
// The span holds the queue's name and never the message body.
func sendTraced(ctx context.Context, sender *azservicebus.Sender, queue string, msg *azservicebus.Message) error {
	ctx, span := otel.Tracer(tracerName).Start(ctx, "send "+queue,
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(
			semconv.MessagingSystemNameAzureServiceBus,
			semconv.MessagingOperationName("send"),
			semconv.MessagingOperationTypeSend,
			semconv.MessagingDestinationName(queue),
		))
	defer span.End()

	if msg.ApplicationProperties == nil {
		msg.ApplicationProperties = map[string]any{}
	}
	otel.GetTextMapPropagator().Inject(ctx, messageCarrier(msg.ApplicationProperties))
	err := sender.SendMessage(ctx, msg, nil)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "send failed")
	}
	return err
}

// startProcessSpan starts the consumer span for one received message. Its
// parent is the producer span whose context the message carries, so the
// trace runs from the request that sent it into the worker. A message
// without one, such as from an older sender, starts a new trace.
func startProcessSpan(ctx context.Context, queue string, msg *azservicebus.ReceivedMessage) (context.Context, trace.Span) {
	ctx = otel.GetTextMapPropagator().Extract(ctx, messageCarrier(msg.ApplicationProperties))
	return otel.Tracer(tracerName).Start(ctx, "process "+queue,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			semconv.MessagingSystemNameAzureServiceBus,
			semconv.MessagingOperationName("process"),
			semconv.MessagingOperationTypeProcess,
			semconv.MessagingDestinationName(queue),
			semconv.MessagingMessageID(msg.MessageID),
			semconv.AzureServiceBusMessageDeliveryCount(int(msg.DeliveryCount)),
		))
}
