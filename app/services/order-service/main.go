package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/messaging/azservicebus"
	_ "github.com/lib/pq"
)

var db *sql.DB

// Set on SIGTERM so /healthz fails and the pod leaves the Service endpoints
var shuttingDown atomic.Bool

var (
	sbClient *azservicebus.Client
	sbSender *azservicebus.Sender
	sbQueue  string
)

type Order struct {
	ID         int             `json:"id"`
	CustomerID string          `json:"customer_id"`
	Status     string          `json:"status"`
	Items      json.RawMessage `json:"items"`
	Total      float64         `json:"total"`
	Currency   string          `json:"currency"`
	Notes      string          `json:"notes,omitempty"`
	CreatedAt  string          `json:"created_at"`
	UpdatedAt  string          `json:"updated_at"`
}

type CreateOrderRequest struct {
	Items    []OrderItem `json:"items"`
	Currency string      `json:"currency"`
	Notes    string      `json:"notes,omitempty"`
}

type OrderItem struct {
	ProductID string  `json:"product_id"`
	Quantity  int     `json:"quantity"`
	Price     float64 `json:"price"`
}

// Valid state transitions
var validTransitions = map[string][]string{
	"pending":    {"confirmed", "cancelled"},
	"confirmed":  {"processing", "cancelled"},
	"processing": {"shipped", "cancelled"},
	"shipped":    {"delivered"},
	"delivered":  {},
	"cancelled":  {},
}

func main() {
	dbURL := requireEnv("DATABASE_URL")

	var err error
	db, err = sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)

	// Before waitForDB, so missing Service Bus settings fail at once. Creating
	// the client and sender opens no connection.
	connectServiceBus()
	waitForDB()
	migrate()

	flushTelemetry, err := setupTelemetry()
	if err != nil {
		log.Fatalf("Failed to set up telemetry: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/healthz", handleHealth)
	mux.HandleFunc("/", handleOrders)
	mux.HandleFunc("/status", handleUpdateStatus)

	port := getEnv("PORT", "8081")
	drainDelay, err := time.ParseDuration(getEnv("SHUTDOWN_DRAIN_DELAY", "5s"))
	if err != nil {
		log.Fatalf("invalid SHUTDOWN_DRAIN_DELAY: %v", err)
	}
	server := &http.Server{
		Addr:         ":" + port,
		Handler:      instrument(requireUser(mux)),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("Order service listening on :%s", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	<-sigChan

	// Fail readiness and keep serving while the pod leaves the Service endpoints,
	// then stop accepting connections and let in-flight requests finish
	log.Printf("Shutting down, draining for %s", drainDelay)
	shuttingDown.Store(true)
	time.Sleep(drainDelay)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown error: %v", err)
	}
	if sbClient != nil {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer closeCancel()
		sbSender.Close(closeCtx)
		sbClient.Close(closeCtx)
	}
	flushTelemetry(context.Background())
}

func migrate() {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS orders (
			id SERIAL PRIMARY KEY,
			customer_id VARCHAR(255) NOT NULL,
			status VARCHAR(20) NOT NULL DEFAULT 'pending',
			items JSONB NOT NULL,
			total DECIMAL(12,2) NOT NULL DEFAULT 0,
			currency VARCHAR(3) NOT NULL DEFAULT 'GBP',
			notes TEXT,
			created_at TIMESTAMP DEFAULT NOW(),
			updated_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_orders_customer ON orders(customer_id)`,
		`CREATE INDEX IF NOT EXISTS idx_orders_status ON orders(status)`,
		`CREATE TABLE IF NOT EXISTS order_events (
			id SERIAL PRIMARY KEY,
			order_id INTEGER NOT NULL REFERENCES orders(id),
			event_type VARCHAR(50) NOT NULL,
			old_status VARCHAR(20),
			new_status VARCHAR(20),
			metadata JSONB,
			created_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_order_events_order ON order_events(order_id)`,
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil {
			log.Fatalf("Migration failed: %v", err)
		}
	}
	log.Println("Order service migrations complete")
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	status := "ok"
	w.Header().Set("Content-Type", "application/json")
	if shuttingDown.Load() {
		status = "shutting down"
		w.WriteHeader(http.StatusServiceUnavailable)
	} else if err := db.Ping(); err != nil {
		status = "unhealthy"
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	body := map[string]string{"status": status, "service": "order-service"}
	if !shuttingDown.Load() {
		body["servicebus"] = serviceBusState()
	}
	json.NewEncoder(w).Encode(body)
}

func handleOrders(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// GET / - list orders (filtered by customer from header)
		// GET /{id} - get specific order
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path != "" && path != "/" {
			getOrder(w, r, path)
		} else {
			listOrders(w, r)
		}
	case http.MethodPost:
		createOrder(w, r)
	default:
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func createOrder(w http.ResponseWriter, r *http.Request) {
	customerID := r.Header.Get("X-User-Email")
	if customerID == "" {
		httpError(w, "missing customer identity", http.StatusBadRequest)
		return
	}

	var req CreateOrderRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if len(req.Items) == 0 {
		httpError(w, "order must have at least one item", http.StatusBadRequest)
		return
	}

	// Calculate total
	var total float64
	for _, item := range req.Items {
		total += item.Price * float64(item.Quantity)
	}

	currency := req.Currency
	if currency == "" {
		currency = "GBP"
	}

	itemsJSON, _ := json.Marshal(req.Items)

	var orderID int
	err := db.QueryRow(
		`INSERT INTO orders (customer_id, status, items, total, currency, notes)
		 VALUES ($1, 'pending', $2, $3, $4, $5) RETURNING id`,
		customerID, itemsJSON, total, currency, req.Notes,
	).Scan(&orderID)

	if err != nil {
		log.Printf("Create order error: %v", err)
		httpError(w, "failed to create order", http.StatusInternalServerError)
		return
	}

	// Record event
	db.Exec(
		`INSERT INTO order_events (order_id, event_type, new_status)
		 VALUES ($1, 'order_created', 'pending')`,
		orderID,
	)

	// Publish to Service Bus for downstream services (inventory reservation, etc.)
	publishEvent(r.Context(), "order.created", map[string]interface{}{
		"order_id":    orderID,
		"customer_id": customerID,
		"items":       req.Items,
		"total":       total,
		"currency":    currency,
	})

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"id":     orderID,
		"status": "pending",
		"total":  total,
	})
}

func listOrders(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")

	query := "SELECT id, customer_id, status, items, total, currency, notes, created_at, updated_at FROM orders WHERE 1=1"
	args := []interface{}{}
	argN := 1

	// Customers see their own orders. Admin and service callers see all.
	if !privileged(r) {
		query += fmt.Sprintf(" AND customer_id = $%d", argN)
		args = append(args, r.Header.Get("X-User-Email"))
		argN++
	}

	if status != "" {
		query += fmt.Sprintf(" AND status = $%d", argN)
		args = append(args, status)
		argN++
	}
	query += " ORDER BY created_at DESC LIMIT 100"

	rows, err := db.Query(query, args...)
	if err != nil {
		httpError(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	orders := []Order{}
	for rows.Next() {
		var o Order
		if err := rows.Scan(&o.ID, &o.CustomerID, &o.Status, &o.Items, &o.Total, &o.Currency, &o.Notes, &o.CreatedAt, &o.UpdatedAt); err != nil {
			httpError(w, "scan failed", http.StatusInternalServerError)
			return
		}
		orders = append(orders, o)
	}
	if err := rows.Err(); err != nil {
		httpError(w, "iteration failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(orders)
}

func getOrder(w http.ResponseWriter, r *http.Request, id string) {
	// Another customer's order gets the same 404 as a missing one
	var o Order
	err := db.QueryRow(
		"SELECT id, customer_id, status, items, total, currency, notes, created_at, updated_at FROM orders WHERE id = $1",
		id,
	).Scan(&o.ID, &o.CustomerID, &o.Status, &o.Items, &o.Total, &o.Currency, &o.Notes, &o.CreatedAt, &o.UpdatedAt)

	if err != nil || !owns(r, o.CustomerID) {
		httpError(w, "order not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(o)
}

func handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		OrderID   int    `json:"order_id"`
		NewStatus string `json:"new_status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	// Customers may only cancel their own order. Every other transition is
	// made by admins and internal callers, such as after payment or shipping.
	if !privileged(r) && req.NewStatus != "cancelled" {
		httpError(w, "customers can only cancel an order", http.StatusForbidden)
		return
	}

	// Get current status. Another customer's order gets the same 404 as a
	// missing one.
	var currentStatus, owner string
	err := db.QueryRow("SELECT status, customer_id FROM orders WHERE id = $1", req.OrderID).Scan(&currentStatus, &owner)
	if err != nil || !owns(r, owner) {
		httpError(w, "order not found", http.StatusNotFound)
		return
	}

	// Validate transition
	allowed, ok := validTransitions[currentStatus]
	if !ok {
		httpError(w, "invalid current status", http.StatusBadRequest)
		return
	}

	valid := false
	for _, s := range allowed {
		if s == req.NewStatus {
			valid = true
			break
		}
	}
	if !valid {
		httpError(w, fmt.Sprintf("cannot transition from %s to %s", currentStatus, req.NewStatus), http.StatusConflict)
		return
	}

	_, err = db.Exec(
		"UPDATE orders SET status = $1, updated_at = NOW() WHERE id = $2",
		req.NewStatus, req.OrderID,
	)
	if err != nil {
		httpError(w, "failed to update order", http.StatusInternalServerError)
		return
	}

	// Record event
	db.Exec(
		`INSERT INTO order_events (order_id, event_type, old_status, new_status)
		 VALUES ($1, 'status_changed', $2, $3)`,
		req.OrderID, currentStatus, req.NewStatus,
	)

	// Publish event
	publishEvent(r.Context(), "order.status_changed", map[string]interface{}{
		"order_id":   req.OrderID,
		"old_status": currentStatus,
		"new_status": req.NewStatus,
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"order_id":   req.OrderID,
		"old_status": currentStatus,
		"new_status": req.NewStatus,
	})
}

func connectServiceBus() {
	queue := requireEnv("SERVICEBUS_QUEUE")
	connStr := os.Getenv("SERVICEBUS_CONNECTION_STRING")
	namespace := os.Getenv("SERVICEBUS_NAMESPACE")
	if connStr == "" && namespace == "" {
		log.Fatal("SERVICEBUS_CONNECTION_STRING or SERVICEBUS_NAMESPACE is required")
	}

	var err error
	if connStr != "" {
		sbClient, err = azservicebus.NewClientFromConnectionString(connStr, nil)
	} else {
		var cred *azidentity.DefaultAzureCredential
		cred, err = azidentity.NewDefaultAzureCredential(nil)
		if err == nil {
			sbClient, err = azservicebus.NewClient(namespace, cred, nil)
		}
	}
	if err != nil {
		log.Fatalf("Failed to create Service Bus client: %v", err)
	}

	sbSender, err = sbClient.NewSender(queue, nil)
	if err != nil {
		log.Fatalf("Failed to create Service Bus sender: %v", err)
	}
	sbQueue = queue
	log.Printf("Publishing events to Service Bus queue %s", queue)

	// The first check runs before the server starts, so /healthz never
	// reports a state nobody has checked
	sbUp.Store(checkServiceBus() == nil)
	go watchServiceBus(time.Tick(5 * time.Second))
}

// sbUp holds the result of the last checkServiceBus, run by watchServiceBus.
var sbUp atomic.Bool

// watchServiceBus runs checkServiceBus on every tick and stores the result,
// so /healthz never waits on Service Bus. That is one link per tick per pod,
// whatever the request rate.
func watchServiceBus(ticks <-chan time.Time) {
	for range ticks {
		sbUp.Store(checkServiceBus() == nil)
	}
}

// serviceBusState is "disabled" without Service Bus, "degraded" while the
// queue is unreachable and "ok" otherwise. It never fails readiness: the
// service still serves, and publishEvent logs the events it cannot send.
func serviceBusState() string {
	if sbClient == nil {
		return "disabled"
	}
	if !sbUp.Load() {
		return "degraded"
	}
	return "ok"
}

// checkServiceBus attaches a new sender link to the queue and closes it.
// sbSender cannot answer this: its open link reports no error until a send
// fails, even after the connection drops.
func checkServiceBus() error {
	sender, err := sbClient.NewSender(sbQueue, nil)
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		sender.Close(ctx)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = sender.NewMessageBatch(ctx, nil)
	return err
}

func publishEvent(ctx context.Context, eventType string, payload map[string]interface{}) {
	// Only unit tests reach this: main exits without Service Bus settings
	if sbSender == nil {
		log.Printf("Event (no Service Bus): %s %v", eventType, payload)
		return
	}

	event := map[string]interface{}{
		"type":      eventType,
		"payload":   payload,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	}
	data, _ := json.Marshal(event)

	contentType := "application/json"
	// The request's trace without its cancellation: the change this event
	// reports is already committed, so it is sent even if the caller has gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := sendTraced(ctx, sbSender, sbQueue, &azservicebus.Message{
		Body:        data,
		Subject:     &eventType,
		ContentType: &contentType,
	})
	if err != nil {
		log.Printf("Failed to publish event %s: %v", eventType, err)
		return
	}
	log.Printf("Event -> Service Bus: %s", string(data))
}

// privileged reports whether the caller may act on every customer's data: an
// admin, or an internal caller such as the scheduler. api-gateway sets
// X-User-Role from the JWT and only issues customer or admin. Internal callers
// send role service themselves.
func privileged(r *http.Request) bool {
	switch r.Header.Get("X-User-Role") {
	case "admin", "service":
		return true
	}
	return false
}

// owns reports whether the caller may see or change data that belongs to
// customer.
func owns(r *http.Request, customer string) bool {
	return privileged(r) || r.Header.Get("X-User-Email") == customer
}

// requireUser rejects requests without the X-User-Email header that
// api-gateway sets from the JWT. Health checks are exempt.
func requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/livez", "/healthz":
		default:
			if r.Header.Get("X-User-Email") == "" {
				httpError(w, "missing user identity", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func httpError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// getEnv returns the value of key, or fallback if it is unset or empty.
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

func waitForDB() {
	for i := 0; i < 120; i++ {
		if err := db.Ping(); err == nil {
			return
		}
		log.Printf("Waiting for database... (%d/120)", i+1)
		time.Sleep(time.Second)
	}
	log.Fatal("Database not ready after 120s")
}
