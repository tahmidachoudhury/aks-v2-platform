package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	"go.opentelemetry.io/otel/codes"
)

// Event represents a message from Service Bus
type Event struct {
	Type      string                 `json:"type"`
	Payload   map[string]interface{} `json:"payload"`
	Timestamp string                 `json:"timestamp"`
}

func main() {
	queue := requireEnv("SERVICEBUS_QUEUE")

	// Internal service URLs for event-driven calls
	services := map[string]string{
		"inventory":    requireEnv("INVENTORY_SERVICE_URL"),
		"payment":      requireEnv("PAYMENT_SERVICE_URL"),
		"notification": requireEnv("NOTIFICATION_SERVICE_URL"),
		"shipping":     requireEnv("SHIPPING_SERVICE_URL"),
		"order":        requireEnv("ORDER_SERVICE_URL"),
	}

	flushTelemetry, err := setupTelemetry()
	if err != nil {
		log.Fatalf("Failed to set up telemetry: %v", err)
	}

	sbClient, err := newServiceBusClient()
	if err != nil {
		log.Fatalf("Failed to create Service Bus client: %v", err)
	}
	receiver, err := sbClient.NewReceiverForQueue(queue, &azservicebus.ReceiverOptions{
		ReceiveMode: azservicebus.ReceiveModePeekLock,
	})
	if err != nil {
		log.Fatalf("Failed to create Service Bus receiver: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// The first check runs before the health server starts, so /healthz
	// never reports a state nobody has checked
	sbUp.Store(checkServiceBus(sbClient, queue) == nil)
	go watchServiceBus(time.Tick(5*time.Second), sbClient, queue)

	// Health check endpoint. It serves nothing else, so it is not
	// instrumented: health checks get no spans or metrics.
	go func() {
		mux := http.NewServeMux()
		mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
		mux.HandleFunc("/healthz", handleHealth)
		port := getEnv("HEALTH_PORT", "8090")
		log.Printf("Worker health check on :%s", port)
		http.ListenAndServe(":"+port, mux)
	}()

	// Graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Println("Shutting down worker...")
		cancel()
	}()

	log.Printf("Worker started, receiving events from Service Bus queue %s...", queue)
	pollAndProcess(ctx, receiver, queue, services)

	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer closeCancel()
	receiver.Close(closeCtx)
	sbClient.Close(closeCtx)
	flushTelemetry(context.Background())
}

func newServiceBusClient() (*azservicebus.Client, error) {
	if connStr := os.Getenv("SERVICEBUS_CONNECTION_STRING"); connStr != "" {
		return azservicebus.NewClientFromConnectionString(connStr, nil)
	}
	namespace := os.Getenv("SERVICEBUS_NAMESPACE")
	if namespace == "" {
		return nil, errors.New("SERVICEBUS_CONNECTION_STRING or SERVICEBUS_NAMESPACE is required")
	}
	cred, err := azidentity.NewDefaultAzureCredential(nil)
	if err != nil {
		return nil, err
	}
	return azservicebus.NewClient(namespace, cred, nil)
}

// handleHealth fails readiness while the worker cannot reach its queue.
// Receiving is its whole job, so a new pod that cannot receive must not
// replace a working one during a rollout. It reads the result watchServiceBus
// stored, so it never waits on Service Bus.
func handleHealth(w http.ResponseWriter, r *http.Request) {
	status := "ok"
	w.Header().Set("Content-Type", "application/json")
	if !sbUp.Load() {
		status = "unhealthy"
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	json.NewEncoder(w).Encode(map[string]string{"status": status, "service": "worker"})
}

// sbUp holds the result of the last checkServiceBus, run by watchServiceBus.
var sbUp atomic.Bool

// watchServiceBus runs checkServiceBus on every tick and stores the result.
// That is one link per tick, whatever the probe rate.
func watchServiceBus(ticks <-chan time.Time, sbClient *azservicebus.Client, queue string) {
	for range ticks {
		sbUp.Store(checkServiceBus(sbClient, queue) == nil)
	}
}

// checkServiceBus attaches a new receiver link to the queue, peeks and closes
// it. A peek on the receive loop's own receiver kept failing after the
// emulator came back, so it is no guide. Peeking locks nothing, so it takes
// no message from the receive loop.
func checkServiceBus(sbClient *azservicebus.Client, queue string) error {
	receiver, err := sbClient.NewReceiverForQueue(queue, nil)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		receiver.Close(ctx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = receiver.PeekMessages(ctx, 1, nil)
	return err
}

func pollAndProcess(ctx context.Context, receiver *azservicebus.Receiver, queue string, services map[string]string) {
	client := &http.Client{Timeout: 10 * time.Second, Transport: tracedTransport(http.DefaultTransport)}

	for {
		messages, err := receiver.ReceiveMessages(ctx, 10, nil)
		if ctx.Err() != nil {
			// Release anything received during shutdown so it is redelivered straight away
			for _, msg := range messages {
				abandon(receiver, msg)
			}
			log.Println("Worker stopped")
			return
		}
		if err != nil {
			log.Printf("Failed to receive messages: %v", err)
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
			continue
		}

		for _, msg := range messages {
			process(receiver, queue, client, services, msg)
		}
	}
}

// process handles one message inside a consumer span that continues the
// sender's trace. It starts from context.Background(), not the receive
// loop's, so a message is handled to the end during shutdown, as before.
func process(receiver *azservicebus.Receiver, queue string, client *http.Client, services map[string]string, msg *azservicebus.ReceivedMessage) {
	ctx, span := startProcessSpan(context.Background(), queue, msg)
	defer span.End()

	var event Event
	if err := json.Unmarshal(msg.Body, &event); err != nil {
		log.Printf("Failed to parse event: %v", err)
		span.SetStatus(codes.Error, "unparsable event")
		abandon(receiver, msg)
		return
	}

	log.Printf("Processing event: %s", event.Type)

	if err := handleEvent(ctx, client, services, event); err != nil {
		log.Printf("Failed to handle event %s: %v", event.Type, err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "handler failed")
		// Abandon so Service Bus redelivers, then dead-letters after max delivery count
		abandon(receiver, msg)
		return
	}

	if err := receiver.CompleteMessage(context.Background(), msg, nil); err != nil {
		log.Printf("Failed to complete message %s: %v", msg.MessageID, err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "complete failed")
		return
	}
	log.Printf("Successfully processed: %s", event.Type)
}

func abandon(receiver *azservicebus.Receiver, msg *azservicebus.ReceivedMessage) {
	if err := receiver.AbandonMessage(context.Background(), msg, nil); err != nil {
		log.Printf("Failed to abandon message %s: %v", msg.MessageID, err)
		return
	}
	log.Printf("Abandoned message %s (delivery %d)", msg.MessageID, msg.DeliveryCount)
}

// handleEvent is called with the message's span in ctx. A call to a service
// made with it joins the trace.
func handleEvent(ctx context.Context, client *http.Client, services map[string]string, event Event) error {
	switch event.Type {

	case "order.created":
		// 1. Reserve inventory
		log.Printf("  -> Reserving inventory for order")
		// POST to inventory-service/reserve with order items
		// If reservation fails, update order status to "cancelled"

		// 2. Process payment
		log.Printf("  -> Processing payment")
		// POST to payment-service/charge
		// If payment fails, release inventory reservation

		// 3. Send confirmation notification
		log.Printf("  -> Sending order confirmation")
		// POST to notification-service/send with order_confirmed template

		// 4. Update order to confirmed
		log.Printf("  -> Confirming order")
		// PUT to order-service/status with new_status: "confirmed"

	case "order.status_changed":
		newStatus, _ := event.Payload["new_status"].(string)

		switch newStatus {
		case "processing":
			// Create shipment
			log.Printf("  -> Creating shipment for order")
			// POST to shipping-service/shipments

		case "shipped":
			// Notify customer
			log.Printf("  -> Sending shipping notification")
			// POST to notification-service/send with order_shipped template

		case "delivered":
			log.Printf("  -> Sending delivery notification")
			// POST to notification-service/send with order_delivered template

		case "cancelled":
			// Release inventory
			log.Printf("  -> Releasing inventory reservation")
			// POST to inventory-service/release

			// Process refund if payment was made
			log.Printf("  -> Processing refund")
			// POST to payment-service/refund
		}

	case "payment.completed":
		log.Printf("  -> Payment successful, confirming order")
		// Update order status to confirmed

	case "payment.failed":
		log.Printf("  -> Payment failed, cancelling order")
		// Release inventory reservation
		// Update order status to cancelled
		// Send payment failed notification

	case "shipment.created":
		log.Printf("  -> Shipment created, updating order to processing")
		// Update order status

	case "shipment.delivered":
		log.Printf("  -> Shipment delivered, updating order")
		// Update order status to delivered
		// Send delivery notification

	default:
		log.Printf("  -> Unknown event type: %s (skipping)", event.Type)
	}

	_ = ctx
	_ = client
	_ = services
	return nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// requireEnv returns the value of key, or exits if it is unset or empty.
func requireEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("%s is required", key)
	}
	return v
}
