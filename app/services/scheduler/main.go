package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "github.com/lib/pq"
	"go.opentelemetry.io/otel"
)

var (
	// running holds the names of jobs that are mid-run, for the shutdown log
	running sync.Map

	db         *sql.DB
	httpClient = &http.Client{Timeout: 10 * time.Second}
	services   map[string]string
)

func main() {
	dbURL := requireEnv("DATABASE_URL")

	var err error
	db, err = sql.Open("postgres", dbURL)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer db.Close()

	// Internal service URLs. Abandoned orders are cancelled through
	// order-service, and expire_reservations fulfils and releases reservations
	// through inventory-service.
	services = map[string]string{
		"order":     requireEnv("ORDER_SERVICE_URL"),
		"inventory": requireEnv("INVENTORY_SERVICE_URL"),
	}

	shutdownTimeout, err := time.ParseDuration(getEnv("SHUTDOWN_TIMEOUT", "20s"))
	if err != nil {
		log.Fatalf("invalid SHUTDOWN_TIMEOUT: %v", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	waitForDB()

	flushTelemetry, err := setupTelemetry()
	if err != nil {
		log.Fatalf("Failed to set up telemetry: %v", err)
	}
	// Traced only now: otelhttp takes the providers when it builds the
	// transport, so it must come after setupTelemetry.
	httpClient.Transport = tracedTransport(http.DefaultTransport)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Health check. It serves nothing else, so it is not instrumented: health
	// checks get no spans or metrics.
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		status := "ok"
		w.Header().Set("Content-Type", "application/json")
		if err := db.Ping(); err != nil {
			status = "unhealthy"
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		json.NewEncoder(w).Encode(map[string]string{"status": status, "service": "scheduler"})
	})
	health := &http.Server{Addr: ":" + getEnv("HEALTH_PORT", "8091"), Handler: mux}
	go func() {
		log.Printf("Scheduler health check on %s", health.Addr)
		if err := health.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("health server error: %v", err)
		}
	}()

	// Graceful shutdown
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		log.Println("Shutting down scheduler...")
		cancel()
	}()

	log.Println("Scheduler started")

	// Run scheduled jobs. Each takes ctx and stops between steps once it is
	// cancelled. On shutdown no new run starts, and the scheduler waits up to
	// shutdownTimeout for a running job before it closes the database.
	var jobs sync.WaitGroup
	schedule := func(interval time.Duration, name string, fn func(context.Context)) {
		jobs.Add(1)
		go func() {
			defer jobs.Done()
			runEvery(ctx, interval, name, fn)
		}()
	}
	schedule(1*time.Minute, "expire_reservations", reconcileReservations)
	schedule(5*time.Minute, "abandoned_carts", detectAbandonedOrders)
	schedule(15*time.Minute, "retry_failed_payments", retryFailedPayments)
	schedule(1*time.Hour, "daily_digest", generateDigest)
	schedule(30*time.Minute, "cleanup_old_events", cleanupOldEvents)

	<-ctx.Done()
	log.Printf("Waiting up to %s for running jobs to finish", shutdownTimeout)
	if !waitTimeout(&jobs, shutdownTimeout) {
		log.Printf("Jobs still running after %s, abandoning %s: closing the database under them", shutdownTimeout, strings.Join(runningJobs(), ", "))
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	health.Shutdown(shutdownCtx)
	flushTelemetry(context.Background())
	log.Println("Scheduler stopped")
}

// waitTimeout waits for wg, giving up after d. It reports whether wg finished.
func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// runningJobs lists the jobs that are mid-run, sorted.
func runningJobs() []string {
	var names []string
	running.Range(func(name, _ interface{}) bool {
		names = append(names, name.(string))
		return true
	})
	sort.Strings(names)
	return names
}

func runEvery(ctx context.Context, interval time.Duration, name string, fn func(context.Context)) {
	log.Printf("Scheduled job '%s' every %s", name, interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Each run is one trace, named for the job, so its calls to other
	// services show under it
	run := func() {
		running.Store(name, true)
		defer running.Delete(name)
		ctx, span := otel.Tracer(tracerName).Start(ctx, name)
		defer span.End()
		fn(ctx)
	}

	// Run immediately on start
	log.Printf("Running job: %s", name)
	run()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			log.Printf("Running job: %s", name)
			start := time.Now()
			run()
			log.Printf("Job '%s' completed in %s", name, time.Since(start))
		}
	}
}

// reconcileReservations is the expire_reservations job, which keeps the name
// its span and the runbooks use (#134). Every order that exists keeps its
// reservation until it ships, is delivered or is cancelled: a pending order's
// is ended by its cancel, from the customer, an admin or abandoned_carts after
// abandonedAfter, or by the backstop once the order has been pending for
// stalePendingAfter. The job first expires the expirable reservations, those
// whose order row does not exist and the backstop's, which needs only the
// database, then settles those of shipped, delivered and cancelled orders
// through inventory-service. The two take different reservations, so the
// order changes no result, and a slow inventory-service cannot hold expiry up.
func reconcileReservations(ctx context.Context) {
	expireReservations(ctx)
	if ctx.Err() == nil {
		settleReservations(ctx)
	}
}

// settleReservations ends the active reservations of shipped, delivered and
// cancelled orders through inventory-service, which does the stock maths.
// /fulfil takes a shipped or delivered order's quantity off stock and
// reserved. /release returns a cancelled order's, which is how a pending
// order's reservation ends once it is cancelled. Both claim only active
// reservations, so a call that failed, or a run cut short, is repeated on the
// next run and never settles a reservation twice. A pending, confirmed or
// processing order is not listed, so its reservation is held. An order with
// no active reservation is not listed either, so it deducts nothing.
func settleReservations(ctx context.Context) {
	rows, err := db.QueryContext(ctx,
		`SELECT DISTINCT r.order_id, o.status FROM reservations r
		 JOIN orders o ON o.id = r.order_id
		 WHERE r.status = 'active' AND o.status IN ('shipped', 'delivered', 'cancelled')
		 ORDER BY r.order_id`,
	)
	if err != nil {
		log.Printf("expire_reservations settle query error: %v", err)
		return
	}
	type order struct {
		id     int
		status string
	}
	var orders []order
	for rows.Next() {
		var o order
		if err := rows.Scan(&o.id, &o.status); err != nil {
			rows.Close()
			log.Printf("expire_reservations settle scan error: %v", err)
			return
		}
		orders = append(orders, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Printf("expire_reservations settle query error: %v", err)
		return
	}

	// Each call answers how many reservations it claimed, under "fulfilled"
	// or "released". A call that claims none, because another run or caller
	// got there first, adds nothing.
	settled := map[string]int{}
	for i, o := range orders {
		if ctx.Err() != nil {
			log.Printf("expire_reservations: shutting down, %d orders left to settle on the next run", len(orders)-i)
			break
		}
		path, outcome := "/fulfil", "fulfilled"
		if o.status == "cancelled" {
			path, outcome = "/release", "released"
		}
		var got map[string]int
		code, err := callService(ctx, http.MethodPost, services["inventory"]+path,
			map[string]interface{}{"order_id": o.id}, &got)
		if code/100 == 2 && err != nil {
			// callService decodes only a 2xx body, so the call went through,
			// and inventory answers only after its commit. Only the count is
			// lost.
			log.Printf("expire_reservations: %s for %s order #%d succeeded (status %d), but its count could not be read: %v", path, o.status, o.id, code, err)
			continue
		}
		if err != nil || code != http.StatusOK {
			log.Printf("expire_reservations: %s for %s order #%d failed (status %d): %v", path, o.status, o.id, code, err)
			continue
		}
		settled[outcome] += got[outcome]
	}

	if settled["fulfilled"]+settled["released"] > 0 {
		log.Printf("Settled reservations: %d fulfilled, %d released", settled["fulfilled"], settled["released"])
	}
}

// orderMissing is true for a reservation whose order row does not exist,
// such as one reserved by hand for an order ID that was never created.
const orderMissing = `NOT EXISTS (SELECT 1 FROM orders WHERE orders.id = reservations.order_id)`

// expirable is true for the reservations expireReservations ends: those whose
// order row is missing and, as the backstop for abandoned_carts, those whose
// order is still pending stalePendingAfter after it was created. A pending
// order with no created_at counts too: abandoned_carts never cancels it, so
// nothing else would end its reservation. Every other reservation is held
// until its order ships, is delivered or is cancelled, and
// settleReservations ends it.
var expirable = fmt.Sprintf(`(%s OR EXISTS (SELECT 1 FROM orders
	WHERE orders.id = reservations.order_id AND orders.status = 'pending'
	AND (orders.created_at < NOW() - INTERVAL '%d minutes' OR orders.created_at IS NULL)))`,
	orderMissing, int(stalePendingAfter/time.Minute))

// expireReservations releases the expired reservations that are expirable. It
// counts those whose order row is missing apart from the backstop's, and logs
// the backstop's as a warning: each is an order abandoned_carts should have
// cancelled.
func expireReservations(ctx context.Context) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, `+orderMissing+` FROM reservations
		 WHERE status = 'active' AND expires_at < NOW() AND `+expirable,
	)
	if err != nil {
		log.Printf("expire_reservations query error: %v", err)
		return
	}
	type reservation struct {
		id       int
		orphaned bool
	}
	var expired []reservation
	for rows.Next() {
		var r reservation
		if err := rows.Scan(&r.id, &r.orphaned); err != nil {
			rows.Close()
			log.Printf("expire_reservations scan error: %v", err)
			return
		}
		expired = append(expired, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		log.Printf("expire_reservations query error: %v", err)
		return
	}

	orphaned, stale := 0, 0
	for i, r := range expired {
		if ctx.Err() != nil {
			log.Printf("expire_reservations: shutting down, %d reservations left for the next run", len(expired)-i)
			break
		}
		released, err := expireReservation(ctx, r.id)
		if err != nil {
			log.Printf("expire_reservations: reservation %d: %v", r.id, err)
			continue
		}
		if !released {
			continue
		}
		if r.orphaned {
			orphaned++
		} else {
			stale++
		}
	}

	if orphaned > 0 {
		log.Printf("Expired %d reservations with no order", orphaned)
	}
	if stale > 0 {
		log.Printf("WARNING: Expired %d reservations of orders pending over %d minutes: abandoned_carts may be failing",
			stale, int(stalePendingAfter/time.Minute))
	}
}

// expireReservation marks one reservation expired and returns its stock, in
// one transaction. The UPDATE claims the reservation only while it is still
// active, so when two runs overlap, or inventory-service releases it first,
// the stock is returned once. The claim checks expirable again, so a
// reservation that stopped being expirable since the list, such as one whose
// order was confirmed, is held.
//
// Before the claim it takes a share lock on the reservation's order row. A
// missing order has no row to lock, which is fine. Under READ COMMITTED the
// claim would otherwise miss a confirm that commits while the claim runs,
// since its UPDATE rechecks only the reservations row. With the lock, an
// order-service status change on that order either commits first, and the
// claim's subquery, which takes its snapshot after the lock, sees it, or it
// waits until this transaction ends. So a confirm racing the backstop either
// keeps the reservation or lands after the expiry, like any confirm after
// the backstop.
//
// It reports whether this call returned the stock. A cancelled ctx rolls the
// transaction back, leaving the reservation active.
func expireReservation(ctx context.Context, id int) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(
		`SELECT 1 FROM orders WHERE id = (SELECT order_id FROM reservations WHERE id = $1) FOR SHARE`,
		id,
	); err != nil {
		return false, err
	}

	var productID string
	var quantity int
	err = tx.QueryRow(
		`UPDATE reservations SET status = 'expired'
		 WHERE id = $1 AND status = 'active' AND `+expirable+`
		 RETURNING product_id, quantity`,
		id,
	).Scan(&productID, &quantity)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if _, err := tx.Exec(
		"UPDATE products SET reserved = GREATEST(reserved - $1, 0), updated_at = NOW() WHERE id = $2",
		quantity, productID,
	); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// abandonedAfter is how long an order may stay pending before
// abandoned_carts cancels it.
const abandonedAfter = 30 * time.Minute

// stalePendingAfter is the backstop for an abandoned_carts that fails to
// cancel: a reservation whose order is still pending this long after it was
// created expires all the same. At 4x abandonedAfter, abandoned_carts has had
// 90 minutes, 18 of its five-minute runs, to cancel the order, so a backstop
// expiry means it is failing rather than late, and a stuck order's stock is
// still back within about 2 hours. An order confirmed after its reservation
// expired this way goes ahead without one, and deducts nothing when it ships.
const stalePendingAfter = 4 * abandonedAfter

// detectAbandonedOrders cancels orders stuck in pending for abandonedAfter,
// through order-service. That cancel is what ends an abandoned cart's
// reservation: a pending order's reservation does not expire until
// stalePendingAfter, the backstop if this job fails. It does not release the
// stock itself. The next expire_reservations run releases it, as for any
// cancelled order, keyed on the order's status at that moment, so an abandoned
// cart's stock comes back up to a minute after its cancel. order-service
// writes a new status without checking the one it read, so a confirm racing
// the cancel can land after it and win. If the confirm lands before the next
// settle run, the order keeps its reservation, which a release here would
// have taken. If it lands after settle has released the cancelled order's
// reservation, the order ends up confirmed with no reservation and deducts
// nothing when it ships. That lost update in order-service is a separate
// issue. It stops between orders, and aborts its service calls, once ctx is
// cancelled.
func detectAbandonedOrders(ctx context.Context) {
	cutoff := time.Now().Add(-abandonedAfter)

	rows, err := db.QueryContext(ctx,
		`SELECT id FROM orders
		 WHERE status = 'pending' AND created_at < $1`,
		cutoff,
	)
	if err != nil {
		log.Printf("abandoned_carts query error: %v", err)
		return
	}
	var orders []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			log.Printf("abandoned_carts scan error: %v", err)
			return
		}
		orders = append(orders, id)
	}
	rows.Close()

	count := 0
	for i, id := range orders {
		if ctx.Err() != nil {
			log.Printf("abandoned_carts: shutting down, %d orders left for the next run", len(orders)-i)
			break
		}
		// Cancel through order-service's state machine, which writes the
		// order_events row and publishes order.status_changed
		code, err := callService(ctx, http.MethodPut, services["order"]+"/status",
			map[string]interface{}{"order_id": id, "new_status": "cancelled"}, nil)
		if err != nil || code != http.StatusOK {
			log.Printf("abandoned_carts: cancelling order #%d failed (status %d): %v", id, code, err)
			continue
		}

		log.Printf("Cancelled abandoned order #%d", id)
		count++
	}

	if count > 0 {
		log.Printf("Cancelled %d abandoned orders", count)
	}
}

// retryFailedPayments attempts to re-process failed payments
func retryFailedPayments(ctx context.Context) {
	cutoff := time.Now().Add(-1 * time.Hour)

	var count int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM payments
		 WHERE status = 'failed' AND created_at > $1`,
		cutoff,
	).Scan(&count); err != nil {
		log.Printf("retry_failed_payments query error: %v", err)
		return
	}

	if count > 0 {
		log.Printf("Found %d failed payments eligible for retry", count)
		// In production: re-queue payment attempts via SQS
		// POST to payment-service/charge for each
	}
}

// generateDigest creates summary stats
func generateDigest(ctx context.Context) {
	var totalOrders, pendingOrders, completedOrders int
	var totalRevenue float64

	today := time.Now().UTC().Truncate(24 * time.Hour)

	// Each query runs with ctx, so a shutdown stops the digest between them
	for _, q := range []struct {
		dest  interface{}
		query string
		args  []interface{}
	}{
		{&totalOrders, "SELECT COUNT(*) FROM orders WHERE created_at >= $1", []interface{}{today}},
		{&pendingOrders, "SELECT COUNT(*) FROM orders WHERE status = 'pending'", nil},
		{&completedOrders, "SELECT COUNT(*) FROM orders WHERE status = 'delivered' AND updated_at >= $1", []interface{}{today}},
		{&totalRevenue, "SELECT COALESCE(SUM(amount), 0) FROM payments WHERE status = 'completed' AND created_at >= $1", []interface{}{today}},
	} {
		if err := db.QueryRowContext(ctx, q.query, q.args...).Scan(q.dest); err != nil {
			log.Printf("daily_digest query error: %v", err)
			return
		}
	}

	log.Printf("Daily digest - Orders today: %d, Pending: %d, Completed: %d, Revenue: %.2f",
		totalOrders, pendingOrders, completedOrders, totalRevenue)

	// In production: send digest via notification-service
}

// cleanupOldEvents removes old tracking/audit data
func cleanupOldEvents(ctx context.Context) {
	cutoff := time.Now().AddDate(0, 0, -90) // 90 days retention

	result, err := db.ExecContext(ctx, "DELETE FROM order_events WHERE created_at < $1", cutoff)
	if err != nil {
		log.Printf("cleanup error: %v", err)
		return
	}

	if rows, _ := result.RowsAffected(); rows > 0 {
		log.Printf("Cleaned up %d old order events", rows)
	}
}

// callService sends a JSON request to another service and returns the status
// code. When out is not nil, a 2xx response's JSON body is decoded into it.
// The backends require X-User-Email, so the scheduler names itself, and role
// service lets it act on any customer's order.
func callService(ctx context.Context, method, url string, body, out interface{}) (int, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-User-Email", "scheduler")
	req.Header.Set("X-User-Role", "service")
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	// Read the body to the end on every return, a decode error included, so
	// the connection goes back to the pool rather than being closed
	defer func() {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}()
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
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
