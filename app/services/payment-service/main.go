package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"math/rand"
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

// Simulates the payment provider: 90% of charges succeed. A variable so tests
// can fix the outcome.
var chargeSucceeds = func() bool { return rand.Intn(10) != 0 }

func main() {
	log.Println("Payment service starting")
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
	mux.HandleFunc("/charge", handleCharge)
	mux.HandleFunc("/refund", handleRefund)
	mux.HandleFunc("/ledger", handleLedger)
	mux.HandleFunc("/balance/", handleBalance)

	port := getEnv("PORT", "8083")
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
		log.Printf("Payment service listening on :%s", port)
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
		`CREATE TABLE IF NOT EXISTS payments (
			id VARCHAR(50) PRIMARY KEY,
			order_id INTEGER NOT NULL,
			customer_id VARCHAR(255) NOT NULL,
			amount DECIMAL(12,2) NOT NULL,
			currency VARCHAR(3) NOT NULL DEFAULT 'GBP',
			status VARCHAR(20) NOT NULL DEFAULT 'pending',
			method VARCHAR(50),
			reference VARCHAR(255),
			created_at TIMESTAMP DEFAULT NOW(),
			updated_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_payments_order ON payments(order_id)`,
		`CREATE INDEX IF NOT EXISTS idx_payments_customer ON payments(customer_id)`,
		`CREATE TABLE IF NOT EXISTS ledger_entries (
			id SERIAL PRIMARY KEY,
			payment_id VARCHAR(50) NOT NULL REFERENCES payments(id),
			entry_type VARCHAR(20) NOT NULL,
			debit DECIMAL(12,2) NOT NULL DEFAULT 0,
			credit DECIMAL(12,2) NOT NULL DEFAULT 0,
			currency VARCHAR(3) NOT NULL DEFAULT 'GBP',
			description TEXT,
			created_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_payment ON ledger_entries(payment_id)`,
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil {
			log.Fatalf("Migration failed: %v", err)
		}
	}
	log.Println("Payment service migrations complete")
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
	body := map[string]string{"status": status, "service": "payment-service"}
	if !shuttingDown.Load() {
		body["servicebus"] = serviceBusState()
	}
	json.NewEncoder(w).Encode(body)
}

func handleCharge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Charges and refunds come from internal callers and admins, not customers
	if !privileged(r) {
		httpError(w, "forbidden", http.StatusForbidden)
		return
	}

	var req struct {
		OrderID    int     `json:"order_id"`
		CustomerID string  `json:"customer_id"`
		Amount     float64 `json:"amount"`
		Currency   string  `json:"currency"`
		Method     string  `json:"method"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	if req.Amount <= 0 {
		httpError(w, "amount must be positive", http.StatusBadRequest)
		return
	}

	paymentID := generatePaymentID()
	currency := req.Currency
	if currency == "" {
		currency = "GBP"
	}

	status := "completed"
	if !chargeSucceeds() {
		status = "failed"
	}

	tx, err := db.Begin()
	if err != nil {
		httpError(w, "transaction failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	_, err = tx.Exec(
		`INSERT INTO payments (id, order_id, customer_id, amount, currency, status, method)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		paymentID, req.OrderID, req.CustomerID, req.Amount, currency, status, req.Method,
	)
	if err != nil {
		httpError(w, "failed to process payment", http.StatusInternalServerError)
		return
	}

	if status == "completed" {
		// Double-entry: debit customer, credit revenue
		if _, err := tx.Exec(
			`INSERT INTO ledger_entries (payment_id, entry_type, debit, currency, description)
			 VALUES ($1, 'charge', $2, $3, $4)`,
			paymentID, req.Amount, currency, fmt.Sprintf("Order #%d payment", req.OrderID),
		); err != nil {
			log.Printf("Ledger insert failed for %s: %v", paymentID, err)
			httpError(w, "failed to record ledger entry", http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(
			`INSERT INTO ledger_entries (payment_id, entry_type, credit, currency, description)
			 VALUES ($1, 'revenue', $2, $3, $4)`,
			paymentID, req.Amount, currency, fmt.Sprintf("Order #%d revenue", req.OrderID),
		); err != nil {
			log.Printf("Ledger insert failed for %s: %v", paymentID, err)
			httpError(w, "failed to record ledger entry", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(); err != nil {
		log.Printf("Commit failed for %s: %v", paymentID, err)
		httpError(w, "failed to process payment", http.StatusInternalServerError)
		return
	}

	// Publish event
	publishEvent(r.Context(), "payment."+status, map[string]interface{}{
		"payment_id":  paymentID,
		"order_id":    req.OrderID,
		"customer_id": req.CustomerID,
		"amount":      req.Amount,
		"currency":    currency,
		"status":      status,
	})

	code := http.StatusCreated
	if status == "failed" {
		code = http.StatusPaymentRequired
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"payment_id": paymentID,
		"order_id":   req.OrderID,
		"amount":     req.Amount,
		"currency":   currency,
		"status":     status,
	})
}

func handleRefund(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Charges and refunds come from internal callers and admins, not customers
	if !privileged(r) {
		httpError(w, "forbidden", http.StatusForbidden)
		return
	}

	var req struct {
		PaymentID string  `json:"payment_id"`
		Amount    float64 `json:"amount"`
		Reason    string  `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	// Work in pence, as the database does. A positive amount under half a
	// penny rounds to nothing, and 0 would mean a full refund, so refuse it.
	requested := math.Round(req.Amount*100) / 100
	if req.Amount > 0 && requested <= 0 {
		httpError(w, "amount must be at least 0.01", http.StatusBadRequest)
		return
	}

	tx, err := db.Begin()
	if err != nil {
		httpError(w, "transaction failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	// Lock the original payment, so concurrent refunds of it run one at a time
	// and each sees what the ones before it refunded
	var originalAmount float64
	var orderID int
	var paymentStatus, customerID, currency string
	var method sql.NullString
	err = tx.QueryRow(
		"SELECT amount, order_id, status, customer_id, currency, method FROM payments WHERE id = $1 FOR UPDATE",
		req.PaymentID,
	).Scan(&originalAmount, &orderID, &paymentStatus, &customerID, &currency, &method)
	if errors.Is(err, sql.ErrNoRows) {
		httpError(w, "payment not found", http.StatusNotFound)
		return
	}
	if err != nil {
		httpError(w, "payment lookup failed", http.StatusInternalServerError)
		return
	}

	if method.String == "refund" || (paymentStatus != "completed" && paymentStatus != "partially_refunded") {
		httpError(w, "can only refund completed or partially refunded payments", http.StatusConflict)
		return
	}

	// A partially refunded payment can be refunded again, up to what is left
	var refunded float64
	if err := tx.QueryRow(
		"SELECT COALESCE(SUM(amount), 0) FROM payments WHERE reference = $1 AND method = 'refund'",
		req.PaymentID,
	).Scan(&refunded); err != nil {
		httpError(w, "refund lookup failed", http.StatusInternalServerError)
		return
	}
	remaining := math.Round((originalAmount-refunded)*100) / 100
	if remaining <= 0 {
		httpError(w, "payment already fully refunded", http.StatusConflict)
		return
	}

	refundAmount := requested
	if refundAmount <= 0 || refundAmount > remaining {
		refundAmount = remaining
	}
	newStatus := "partially_refunded"
	if refundAmount >= remaining {
		newStatus = "refunded"
	}

	refundID := generatePaymentID()

	_, err = tx.Exec(
		`INSERT INTO payments (id, order_id, customer_id, amount, currency, status, method, reference)
		 VALUES ($1, $2, $3, $4, $5, 'completed', 'refund', $6)`,
		refundID, orderID, customerID, refundAmount, currency, req.PaymentID,
	)
	if err != nil {
		httpError(w, "refund insert failed", http.StatusInternalServerError)
		return
	}

	// Reverse ledger entries
	if _, err := tx.Exec(
		`INSERT INTO ledger_entries (payment_id, entry_type, credit, currency, description)
		 VALUES ($1, 'refund', $2, $3, $4)`,
		refundID, refundAmount, currency, fmt.Sprintf("Refund for payment %s: %s", req.PaymentID, req.Reason),
	); err != nil {
		log.Printf("Ledger insert failed for refund %s: %v", refundID, err)
		httpError(w, "failed to record ledger entry", http.StatusInternalServerError)
		return
	}

	if _, err := tx.Exec(
		"UPDATE payments SET status = $1, updated_at = NOW() WHERE id = $2",
		newStatus, req.PaymentID,
	); err != nil {
		httpError(w, "failed to update payment", http.StatusInternalServerError)
		return
	}

	if err := tx.Commit(); err != nil {
		httpError(w, "refund failed", http.StatusInternalServerError)
		return
	}

	publishEvent(r.Context(), "payment.refunded", map[string]interface{}{
		"refund_id":  refundID,
		"payment_id": req.PaymentID,
		"order_id":   orderID,
		"amount":     refundAmount,
		"reason":     req.Reason,
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"refund_id":  refundID,
		"payment_id": req.PaymentID,
		"amount":     refundAmount,
		"status":     "completed",
	})
}

func handleLedger(w http.ResponseWriter, r *http.Request) {
	query := `SELECT le.id, le.payment_id, le.entry_type, le.debit, le.credit, le.currency, le.description, le.created_at
		 FROM ledger_entries le`
	args := []interface{}{}
	// Customers see the entries for their own payments. Admin and service
	// callers see all.
	if !privileged(r) {
		query += ` JOIN payments p ON p.id = le.payment_id WHERE p.customer_id = $1`
		args = append(args, r.Header.Get("X-User-Email"))
	}
	query += ` ORDER BY le.created_at DESC LIMIT 100`

	rows, err := db.Query(query, args...)
	if err != nil {
		httpError(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	type Entry struct {
		ID          int     `json:"id"`
		PaymentID   string  `json:"payment_id"`
		EntryType   string  `json:"entry_type"`
		Debit       float64 `json:"debit"`
		Credit      float64 `json:"credit"`
		Currency    string  `json:"currency"`
		Description string  `json:"description"`
		CreatedAt   string  `json:"created_at"`
	}

	entries := []Entry{}
	for rows.Next() {
		var e Entry
		rows.Scan(&e.ID, &e.PaymentID, &e.EntryType, &e.Debit, &e.Credit, &e.Currency, &e.Description, &e.CreatedAt)
		entries = append(entries, e)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(entries)
}

func handleBalance(w http.ResponseWriter, r *http.Request) {
	customerID := strings.TrimPrefix(r.URL.Path, "/balance/")
	if customerID == "" {
		httpError(w, "customer id required", http.StatusBadRequest)
		return
	}
	if !owns(r, customerID) {
		httpError(w, "forbidden", http.StatusForbidden)
		return
	}

	var totalCharged, totalRefunded float64
	err := db.QueryRow(
		"SELECT COALESCE(SUM(amount), 0) FROM payments WHERE customer_id = $1 AND status IN ('completed', 'partially_refunded', 'refunded') AND (method IS NULL OR method != 'refund')",
		customerID,
	).Scan(&totalCharged)
	if err == nil {
		err = db.QueryRow(
			"SELECT COALESCE(SUM(amount), 0) FROM payments WHERE customer_id = $1 AND method = 'refund'",
			customerID,
		).Scan(&totalRefunded)
	}
	if err != nil {
		log.Printf("balance query error: %v", err)
		httpError(w, "query failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"customer_id":    customerID,
		"total_charged":  totalCharged,
		"total_refunded": totalRefunded,
		"net":            totalCharged - totalRefunded,
	})
}

func generatePaymentID() string {
	return fmt.Sprintf("pay_%d_%d", time.Now().UnixNano(), rand.Intn(10000))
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
