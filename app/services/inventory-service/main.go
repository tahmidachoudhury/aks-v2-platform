package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lib/pq"
)

var db *sql.DB

// Set on SIGTERM so /healthz fails and the pod leaves the Service endpoints
var shuttingDown atomic.Bool

type Product struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	SKU       string  `json:"sku"`
	Price     float64 `json:"price"`
	Stock     int     `json:"stock"`
	Reserved  int     `json:"reserved"`
	Available int     `json:"available"`
	CreatedAt string  `json:"created_at"`
	UpdatedAt string  `json:"updated_at"`
}

type Reservation struct {
	ID        int    `json:"id"`
	OrderID   int    `json:"order_id"`
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
	Status    string `json:"status"`
	ExpiresAt string `json:"expires_at"`
	CreatedAt string `json:"created_at"`
}

func main() {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		log.Fatal("DATABASE_URL is required")
	}

	var err error
	db, err = sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(5 * time.Minute)
	waitForDB()
	migrate()

	flushTelemetry, err := setupTelemetry()
	if err != nil {
		log.Fatalf("Failed to set up telemetry: %v", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/healthz", handleHealth)
	mux.HandleFunc("/products", handleProducts)
	mux.HandleFunc("/products/", handleProduct)
	mux.HandleFunc("/reserve", handleReserve)
	mux.HandleFunc("/release", handleRelease)
	mux.HandleFunc("/fulfil", handleFulfil)
	mux.HandleFunc("/low-stock", handleLowStock)

	port := getEnv("PORT", "8082")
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
		log.Printf("Inventory service listening on :%s", port)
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
	flushTelemetry(context.Background())
}

func migrate() {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS products (
			id VARCHAR(50) PRIMARY KEY,
			name VARCHAR(255) NOT NULL,
			sku VARCHAR(100) UNIQUE NOT NULL,
			price DECIMAL(10,2) NOT NULL,
			stock INTEGER NOT NULL DEFAULT 0,
			reserved INTEGER NOT NULL DEFAULT 0,
			created_at TIMESTAMP DEFAULT NOW(),
			updated_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_products_sku ON products(sku)`,
		`CREATE TABLE IF NOT EXISTS reservations (
			id SERIAL PRIMARY KEY,
			order_id INTEGER NOT NULL,
			product_id VARCHAR(50) NOT NULL REFERENCES products(id),
			quantity INTEGER NOT NULL,
			status VARCHAR(20) NOT NULL DEFAULT 'active',
			expires_at TIMESTAMP NOT NULL,
			created_at TIMESTAMP DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_reservations_order ON reservations(order_id)`,
		`CREATE INDEX IF NOT EXISTS idx_reservations_status ON reservations(status)`,
	}
	for _, m := range migrations {
		if _, err := db.Exec(m); err != nil {
			log.Fatalf("Migration failed: %v", err)
		}
	}
	log.Println("Inventory service migrations complete")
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
	json.NewEncoder(w).Encode(map[string]string{"status": status, "service": "inventory-service"})
}

func handleProducts(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rows, err := db.Query(
			"SELECT id, name, sku, price, stock, reserved, created_at, updated_at FROM products ORDER BY name LIMIT 100",
		)
		if err != nil {
			httpError(w, "query failed", http.StatusInternalServerError)
			return
		}
		defer rows.Close()

		// A failed scan or a dropped connection must not pass for a short list
		products := []Product{}
		for rows.Next() {
			var p Product
			if err := rows.Scan(&p.ID, &p.Name, &p.SKU, &p.Price, &p.Stock, &p.Reserved, &p.CreatedAt, &p.UpdatedAt); err != nil {
				httpError(w, "scan failed", http.StatusInternalServerError)
				return
			}
			p.Available = p.Stock - p.Reserved
			products = append(products, p)
		}
		if err := rows.Err(); err != nil {
			httpError(w, "iteration failed", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(products)

	case http.MethodPost:
		if r.Header.Get("X-User-Role") != "admin" {
			httpError(w, "only admins can add products", http.StatusForbidden)
			return
		}
		var p struct {
			ID    string  `json:"id"`
			Name  string  `json:"name"`
			SKU   string  `json:"sku"`
			Price float64 `json:"price"`
			Stock int     `json:"stock"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			httpError(w, "invalid request body", http.StatusBadRequest)
			return
		}
		// The id must be reachable at /products/{id}. An empty id has no URL, ServeMux
		// cleans and redirects "." and "..", and a "/" makes the id more than one
		// path segment, which is ambiguous, and a "//" in it gets cleaned.
		p.ID, p.Name, p.SKU = strings.TrimSpace(p.ID), strings.TrimSpace(p.Name), strings.TrimSpace(p.SKU)
		if p.ID == "" || p.Name == "" || p.SKU == "" {
			httpError(w, "id, name and sku required", http.StatusBadRequest)
			return
		}
		if p.ID == "." || p.ID == ".." || strings.Contains(p.ID, "/") {
			httpError(w, "id must not contain / or be . or ..", http.StatusBadRequest)
			return
		}
		// Negative stock makes available negative and puts the product on /low-stock
		if p.Price < 0 || p.Stock < 0 {
			httpError(w, "price and stock must not be negative", http.StatusBadRequest)
			return
		}

		_, err := db.Exec(
			"INSERT INTO products (id, name, sku, price, stock) VALUES ($1, $2, $3, $4, $5)",
			p.ID, p.Name, p.SKU, p.Price, p.Stock,
		)
		if err != nil {
			log.Printf("create product failed: %v", err)
			msg, code := createError(err)
			httpError(w, msg, code)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]string{"id": p.ID, "status": "created"})

	default:
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// createError maps a failed product INSERT to a message and status for the
// caller. The driver's own text names columns, types and constraints, so it
// goes to the log, never the response. A duplicate id or sku is a conflict.
// A value the schema rejects is the caller's error: a check violation, or a
// data exception such as a string too long or a number out of range.
// Anything else, such as a lost connection, is the server's.
func createError(err error) (string, int) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch {
		case pqErr.Code == "23505": // unique_violation
			return "a product with this id or sku already exists", http.StatusConflict
		case pqErr.Code == "23514", pqErr.Code.Class() == "22": // check_violation, data_exception
			return "a value is too long or out of range", http.StatusBadRequest
		}
	}
	return "failed to create product", http.StatusInternalServerError
}

func handleProduct(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/products/")
	if id == "" {
		httpError(w, "product id required", http.StatusBadRequest)
		return
	}

	var p Product
	err := db.QueryRow(
		"SELECT id, name, sku, price, stock, reserved, created_at, updated_at FROM products WHERE id = $1",
		id,
	).Scan(&p.ID, &p.Name, &p.SKU, &p.Price, &p.Stock, &p.Reserved, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		httpError(w, "product not found", http.StatusNotFound)
		return
	}
	p.Available = p.Stock - p.Reserved

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(p)
}

func handleReserve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Orders reserve and release stock through internal callers, not customers
	if !privileged(r) {
		httpError(w, "forbidden", http.StatusForbidden)
		return
	}

	var req struct {
		OrderID int `json:"order_id"`
		Items   []struct {
			ProductID string `json:"product_id"`
			Quantity  int    `json:"quantity"`
		} `json:"items"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}
	// A zero quantity reserves nothing, and a negative one would raise stock
	// once /fulfil deducts it (#134), so either is refused before any lock
	for _, item := range req.Items {
		if item.Quantity <= 0 {
			httpError(w, fmt.Sprintf("invalid quantity for %s: %d, must be at least 1", item.ProductID, item.Quantity), http.StatusBadRequest)
			return
		}
	}

	tx, err := db.Begin()
	if err != nil {
		httpError(w, "transaction failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	// The scheduler expires a reservation, never before expiresAt, only when
	// its order row does not exist or, as a backstop for abandoned_carts, its
	// order is still pending 2 hours after it was created. Any other order's
	// reservation is held until the order ships, is delivered or is cancelled,
	// so for it expiresAt has no effect (#134).
	expiresAt := time.Now().Add(15 * time.Minute)

	// Lock the products by id, the order /fulfil and /release lock them in
	// (settleReservations in this file), so a reserve and a settle that
	// share products cannot deadlock
	sort.Slice(req.Items, func(i, j int) bool { return req.Items[i].ProductID < req.Items[j].ProductID })
	for _, item := range req.Items {
		// Check available stock with row lock
		var stock, reserved int
		err := tx.QueryRow(
			"SELECT stock, reserved FROM products WHERE id = $1 FOR UPDATE",
			item.ProductID,
		).Scan(&stock, &reserved)
		if err != nil {
			httpError(w, fmt.Sprintf("product %s not found", item.ProductID), http.StatusNotFound)
			return
		}

		available := stock - reserved
		if available < item.Quantity {
			httpError(w, fmt.Sprintf("insufficient stock for %s: available %d, requested %d",
				item.ProductID, available, item.Quantity), http.StatusConflict)
			return
		}

		// Reserve stock
		if _, err := tx.Exec("UPDATE products SET reserved = reserved + $1, updated_at = NOW() WHERE id = $2",
			item.Quantity, item.ProductID); err != nil {
			httpError(w, "reservation update failed", http.StatusInternalServerError)
			return
		}

		if _, err := tx.Exec(
			"INSERT INTO reservations (order_id, product_id, quantity, status, expires_at) VALUES ($1, $2, $3, 'active', $4)",
			req.OrderID, item.ProductID, item.Quantity, expiresAt,
		); err != nil {
			httpError(w, "reservation insert failed", http.StatusInternalServerError)
			return
		}
	}

	if err := tx.Commit(); err != nil {
		httpError(w, "reservation failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	json.NewEncoder(w).Encode(map[string]interface{}{
		"order_id":   req.OrderID,
		"status":     "reserved",
		"expires_at": expiresAt.Format(time.RFC3339),
	})
}

// handleRelease returns an order's reserved stock, for an order that will
// not go ahead.
func handleRelease(w http.ResponseWriter, r *http.Request) {
	settleReservations(w, r, "released",
		"UPDATE products SET reserved = GREATEST(reserved - $1, 0), updated_at = NOW() WHERE id = $2")
}

// handleFulfil takes an order's reserved stock out of stock for good, once
// the order has shipped (#134). The scheduler calls it for each shipped or
// delivered order that still has an active reservation.
func handleFulfil(w http.ResponseWriter, r *http.Request) {
	settleReservations(w, r, "fulfilled",
		"UPDATE products SET stock = stock - $1, reserved = GREATEST(reserved - $1, 0), updated_at = NOW() WHERE id = $2")
}

// settleReservations moves an order's active reservations to status and runs
// productUpdate, with the quantity and product id, for each one, in one
// transaction. It answers how many it settled, under the status's name.
func settleReservations(w http.ResponseWriter, r *http.Request, status, productUpdate string) {
	if r.Method != http.MethodPost {
		httpError(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Orders reserve and settle stock through internal callers, not customers
	if !privileged(r) {
		httpError(w, "forbidden", http.StatusForbidden)
		return
	}

	var req struct {
		OrderID int `json:"order_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httpError(w, "invalid request body", http.StatusBadRequest)
		return
	}

	tx, err := db.Begin()
	if err != nil {
		httpError(w, "transaction failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	// Claim the order's active reservations before touching any stock. The
	// UPDATE takes only rows still active, so a repeated call settles
	// nothing, and when the scheduler's expire_reservations claims a row at
	// the same time, only one of them changes its stock.
	rows, err := tx.Query(
		`UPDATE reservations SET status = $2
		 WHERE order_id = $1 AND status = 'active'
		 RETURNING product_id, quantity`,
		req.OrderID, status,
	)
	if err != nil {
		httpError(w, "claim failed", http.StatusInternalServerError)
		return
	}

	type item struct {
		productID string
		quantity  int
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.productID, &it.quantity); err != nil {
			rows.Close()
			httpError(w, "scan failed", http.StatusInternalServerError)
			return
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		httpError(w, "iteration failed", http.StatusInternalServerError)
		return
	}

	// Lock the products in one order, by id, so two settles that share
	// products wait for each other rather than deadlock
	sort.Slice(items, func(i, j int) bool { return items[i].productID < items[j].productID })
	for _, it := range items {
		if _, err := tx.Exec(productUpdate, it.quantity, it.productID); err != nil {
			httpError(w, "stock update failed", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		httpError(w, "commit failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{
		"order_id": req.OrderID,
		status:     len(items),
	})
}

func handleLowStock(w http.ResponseWriter, r *http.Request) {
	threshold := 10
	rows, err := db.Query(
		"SELECT id, name, sku, stock, reserved FROM products WHERE (stock - reserved) < $1 ORDER BY (stock - reserved) ASC",
		threshold,
	)
	if err != nil {
		httpError(w, "query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	type LowStockItem struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		SKU       string `json:"sku"`
		Stock     int    `json:"stock"`
		Reserved  int    `json:"reserved"`
		Available int    `json:"available"`
	}

	items := []LowStockItem{}
	for rows.Next() {
		var i LowStockItem
		rows.Scan(&i.ID, &i.Name, &i.SKU, &i.Stock, &i.Reserved)
		i.Available = i.Stock - i.Reserved
		items = append(items, i)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(items)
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
