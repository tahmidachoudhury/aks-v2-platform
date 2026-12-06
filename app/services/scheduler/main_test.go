package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestMain(m *testing.M) {
	// The subprocess in TestMainRefusesToStart runs main itself
	if os.Getenv("SCHEDULER_TEST_RUN_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// The settings main exits without, as key=value. sql.Open does not connect,
// so the database URL need not reach a database.
var requiredEnv = []string{
	"DATABASE_URL=unused",
	"ORDER_SERVICE_URL=http://order-service:8081",
	"INVENTORY_SERVICE_URL=http://inventory-service:8082",
}

// withoutEnv returns requiredEnv less the entry for key. An empty key keeps
// every entry.
func withoutEnv(key string) []string {
	var env []string
	for _, kv := range requiredEnv {
		if !strings.HasPrefix(kv, key+"=") {
			env = append(env, kv)
		}
	}
	return env
}

// Pins #18: the scheduler exits on startup when the database or a service URL
// is unset, rather than falling back to a built-in value.
func TestMainRefusesToStart(t *testing.T) {
	type test struct {
		name    string
		env     []string
		wantLog string
	}
	tests := []test{
		// With every setting, main gets past the checks and stops at the next bad
		// one, before it waits for the database
		{"all set", append(withoutEnv(""), "SHUTDOWN_TIMEOUT=soon"), "invalid SHUTDOWN_TIMEOUT"},
	}
	for _, kv := range requiredEnv {
		key, _, _ := strings.Cut(kv, "=")
		tests = append(tests, test{key + " unset", withoutEnv(key), key + " is required"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// If main ever starts its jobs instead, the timeout kills it and the test fails
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
			for _, kv := range os.Environ() {
				key, _, _ := strings.Cut(kv, "=")
				if !strings.HasSuffix(key, "_SERVICE_URL") && key != "DATABASE_URL" && key != "SHUTDOWN_TIMEOUT" {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, "SCHEDULER_TEST_RUN_MAIN=1", "HEALTH_PORT=0")
			cmd.Env = append(cmd.Env, tt.env...)

			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || ctx.Err() != nil {
				t.Fatalf("main exited with %v, want exit status 1. Output:\n%s", err, out)
			}
			if !strings.Contains(string(out), tt.wantLog) {
				t.Errorf("output %q does not contain %q", out, tt.wantLog)
			}
		})
	}
}

// mockDB points the package-level db at a sqlmock and checks every
// expectation was met when the test ends.
func mockDB(t *testing.T) sqlmock.Sqlmock {
	t.Helper()
	conn, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	db = conn
	t.Cleanup(func() {
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Errorf("unmet SQL expectations: %v", err)
		}
		conn.Close()
	})
	return mock
}

func sqlText(s string) string { return regexp.QuoteMeta(s) }

// The expiry SQL. A reservation expires when its order row does not exist or,
// as the backstop for abandoned_carts, when its order is still pending 2 hours
// after it was created or has no created_at. Any other order keeps its
// reservation until settleReservations ends it (#134). The list also says
// which of the two each reservation is.
const (
	orderMissingSQL = "NOT EXISTS (SELECT 1 FROM orders WHERE orders.id = reservations.order_id)"
	expirableSQL    = "(" + orderMissingSQL + " OR EXISTS (SELECT 1 FROM orders WHERE orders.id = reservations.order_id AND orders.status = 'pending' AND (orders.created_at < NOW() - INTERVAL '120 minutes' OR orders.created_at IS NULL)))"
)

var (
	expiredList  = sqlText("SELECT id, " + orderMissingSQL + " FROM reservations WHERE status = 'active' AND expires_at < NOW() AND " + expirableSQL)
	orderLock    = sqlText("SELECT 1 FROM orders WHERE id = (SELECT order_id FROM reservations WHERE id = $1) FOR SHARE")
	expiredClaim = sqlText("UPDATE reservations SET status = 'expired' WHERE id = $1 AND status = 'active' AND " + expirableSQL)
)

// orphans is the expiry list's reply for reservations whose order row does
// not exist.
func orphans(ids ...int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"id", "orphaned"})
	for _, id := range ids {
		rows.AddRow(id, true)
	}
	return rows
}

// beginExpiry expects the start of expireReservation's transaction for
// reservation id: BEGIN, then the share lock on its order row, which comes
// before the claim so a confirm in flight is either seen or made to wait.
func beginExpiry(mock sqlmock.Sqlmock, id int) {
	mock.ExpectBegin()
	mock.ExpectExec(orderLock).WithArgs(id).WillReturnResult(sqlmock.NewResult(0, 1))
}

// call is one request a fake backend received.
type call struct {
	Service string
	Method  string
	Path    string
	User    string
	Body    map[string]interface{}
}

// fakeBackends starts stand-ins for order-service and inventory-service and
// points services at them. status picks each response code by service and
// order ID. The returned function lists the calls received so far.
func fakeBackends(t *testing.T, status func(service string, orderID int) int) func() []call {
	t.Helper()
	var mu sync.Mutex
	var calls []call
	serve := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c := call{Service: name, Method: r.Method, Path: r.URL.Path, User: r.Header.Get("X-User-Email")}
			json.NewDecoder(r.Body).Decode(&c.Body)
			mu.Lock()
			calls = append(calls, c)
			mu.Unlock()
			id, _ := c.Body["order_id"].(float64)
			w.WriteHeader(status(name, int(id)))
		}))
	}
	order, inventory := serve("order"), serve("inventory")
	t.Cleanup(order.Close)
	t.Cleanup(inventory.Close)

	orig := services
	services = map[string]string{"order": order.URL, "inventory": inventory.URL}
	t.Cleanup(func() { services = orig })
	return func() []call {
		mu.Lock()
		defer mu.Unlock()
		return append([]call(nil), calls...)
	}
}

// Pins #123: abandoned orders are cancelled through order-service's state
// machine, not with a direct UPDATE. Pins #134: the job never calls
// inventory-service. The next expire_reservations run releases a cancelled
// order's stock, keyed on the order's status at that moment, so a confirm
// that wins the race with the cancel keeps its stock only if its write lands
// before that run settles the order. One that lands after leaves a confirmed
// order with no reservation, through order-service's unconditional status
// write, a separate issue.
func TestDetectAbandonedOrders(t *testing.T) {
	cancel := func(id int) call {
		return call{"order", http.MethodPut, "/status", "scheduler", map[string]interface{}{"order_id": float64(id), "new_status": "cancelled"}}
	}
	ok := func(string, int) int { return http.StatusOK }

	tests := []struct {
		name   string
		orders []int
		status func(service string, orderID int) int
		want   []call
	}{
		{
			name:   "cancels and leaves the release to expire_reservations",
			orders: []int{5},
			status: ok,
			want:   []call{cancel(5)},
		},
		{
			name:   "cancels every abandoned order and never calls inventory-service",
			orders: []int{5, 6, 7},
			status: ok,
			want:   []call{cancel(5), cancel(6), cancel(7)},
		},
		{
			name:   "refused cancel is left for the next run",
			orders: []int{5},
			status: func(s string, _ int) int {
				if s == "order" {
					return http.StatusConflict
				}
				return http.StatusOK
			},
			want: []call{cancel(5)},
		},
		{
			name:   "one failure does not stop the rest",
			orders: []int{5, 6},
			status: func(s string, id int) int {
				if s == "order" && id == 5 {
					return http.StatusBadGateway
				}
				return http.StatusOK
			},
			want: []call{cancel(5), cancel(6)},
		},
		{
			name:   "nothing abandoned",
			orders: nil,
			status: ok,
			want:   nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := fakeBackends(t, tt.status)
			mock := mockDB(t)
			rows := sqlmock.NewRows([]string{"id"})
			for _, id := range tt.orders {
				rows.AddRow(id)
			}
			// Only the read is expected. sqlmock fails any other statement.
			mock.ExpectQuery(sqlText("WHERE status = 'pending' AND created_at < $1")).
				WithArgs(sqlmock.AnyArg()).WillReturnRows(rows)

			detectAbandonedOrders(context.Background())

			made := calls()
			for _, c := range made {
				if c.Service == "inventory" {
					t.Errorf("called inventory-service %s %s, want no call", c.Method, c.Path)
				}
			}
			got, _ := json.Marshal(made)
			want, _ := json.Marshal(tt.want)
			if string(got) != string(want) {
				t.Errorf("calls:\n got  %s\n want %s", got, want)
			}
		})
	}
}

func TestDetectAbandonedOrdersBackendDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	orig := services
	services = map[string]string{"order": down.URL, "inventory": down.URL}
	t.Cleanup(func() { services = orig })

	mock := mockDB(t)
	mock.ExpectQuery(sqlText("WHERE status = 'pending'")).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5))

	// Must log and move on, not panic or block
	detectAbandonedOrders(context.Background())
}

// Pins #19: a shutdown mid-run aborts the call in flight and starts no more,
// so the job cannot hold up the scheduler's exit.
func TestDetectAbandonedOrdersStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	hang := make(chan struct{})
	calls := fakeBackends(t, func(_ string, id int) int {
		// Shut down while order-service is handling the first cancel, and
		// never answer it
		if id == 5 {
			cancel()
			<-hang
		}
		return http.StatusOK
	})
	t.Cleanup(func() { close(hang) })
	mock := mockDB(t)
	mock.ExpectQuery(sqlText("WHERE status = 'pending'")).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5).AddRow(6).AddRow(7))
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })

	done := make(chan struct{})
	go func() {
		detectAbandonedOrders(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("detectAbandonedOrders did not return after its context was cancelled")
	}

	got := calls()
	if len(got) != 1 || got[0].Path != "/status" || got[0].Body["order_id"] != float64(5) {
		t.Errorf("calls = %+v, want only the cancel for order 5", got)
	}
	// Orders 6 and 7 are left for the next run, not tried and failed
	if !strings.Contains(logs.String(), "2 orders left for the next run") || strings.Contains(logs.String(), "order #6") {
		t.Errorf("logs = %q, want the loop to stop before order 6", logs.String())
	}
}

func TestDetectAbandonedOrdersCancelledBeforeStart(t *testing.T) {
	calls := fakeBackends(t, func(string, int) int { return http.StatusOK })
	mockDB(t) // a cancelled context runs no query

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	detectAbandonedOrders(ctx)

	if got := calls(); len(got) != 0 {
		t.Errorf("calls = %+v, want none", got)
	}
}

func TestDetectAbandonedOrdersQueryError(t *testing.T) {
	calls := fakeBackends(t, func(string, int) int { return http.StatusOK })
	mock := mockDB(t)
	mock.ExpectQuery(sqlText("WHERE status = 'pending'")).WillReturnError(errors.New("db down"))

	detectAbandonedOrders(context.Background())

	if got := calls(); len(got) != 0 {
		t.Errorf("calls = %+v, want none", got)
	}
}

func TestCallService(t *testing.T) {
	headers := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	tests := []struct {
		name     string
		url      string
		wantCode int
		wantErr  bool
	}{
		{"returns the status code", srv.URL + "/status", http.StatusAccepted, false},
		{"bad url", "://nope", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, err := callService(context.Background(), http.MethodPut, tt.url, map[string]int{"order_id": 1}, nil)
			if (err != nil) != tt.wantErr || code != tt.wantCode {
				t.Fatalf("callService = %d, %v; want %d, err %v", code, err, tt.wantCode, tt.wantErr)
			}
		})
	}
	// The backends require X-User-Email (#126), so the scheduler names itself,
	// and role service lets it cancel any customer's order
	got := <-headers
	if got.Get("X-User-Email") != "scheduler" || got.Get("X-User-Role") != "service" || got.Get("Content-Type") != "application/json" {
		t.Errorf("headers = %v", got)
	}
}

// #134: callService decodes a 2xx body into out, and leaves out alone on an
// error status, so a caller never counts what a failed call did not do.
func TestCallServiceDecodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			http.Error(w, `{"error":"stock update failed"}`, http.StatusInternalServerError)
			return
		}
		io.WriteString(w, `{"order_id":7,"fulfilled":2}`)
	}))
	defer srv.Close()

	var got map[string]int
	if code, err := callService(context.Background(), http.MethodPost, srv.URL+"/fulfil", nil, &got); err != nil || code != http.StatusOK || got["fulfilled"] != 2 {
		t.Errorf("callService = %d, %v, %v; want 200 and fulfilled 2", code, err, got)
	}
	got = nil
	if code, err := callService(context.Background(), http.MethodPost, srv.URL+"/fail", nil, &got); err != nil || code != http.StatusInternalServerError || got != nil {
		t.Errorf("callService = %d, %v, %v; want 500 and nothing decoded", code, err, got)
	}
}

// A 2xx body that fails to decode is still read to the end, so its
// connection is reused rather than closed. The decoder stops at the bad JSON
// after its first read. With a body of a few KB, closing it unread still let
// the connection be reused in most runs, so the body is 1 MiB, which an
// unread close never leaves reusable.
func TestCallServiceReusesConnectionAfterDecodeError(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not json"+strings.Repeat(" ", 1<<20))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()

	for i := 0; i < 3; i++ {
		var got map[string]int
		if code, err := callService(context.Background(), http.MethodPost, srv.URL, nil, &got); err == nil || code != http.StatusOK {
			t.Fatalf("callService = %d, %v; want 200 and a decode error", code, err)
		}
	}
	if n := conns.Load(); n != 1 {
		t.Errorf("opened %d connections for 3 calls, want 1", n)
	}
}

// Pins #19: runEvery runs the job straight away, starts no new run after the
// context is cancelled, and does not return while a run is in progress.
func TestRunEveryFinishesRunningJob(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var jobCtx context.Context
	job := func(ctx context.Context) {
		if runs.Add(1) == 1 {
			jobCtx = ctx
			close(started)
			<-release
		}
	}

	done := make(chan struct{})
	go func() {
		runEvery(ctx, time.Millisecond, "test", job)
		close(done)
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("job did not run on start")
	}

	// The shutdown log names the jobs it would abandon
	if got := runningJobs(); len(got) != 1 || got[0] != "test" {
		t.Errorf("runningJobs = %v while the job runs, want [test]", got)
	}

	cancel()
	select {
	case <-done:
		t.Fatal("runEvery returned while the job was still running")
	case <-time.After(50 * time.Millisecond):
	}
	if jobCtx.Err() == nil {
		t.Error("the job's context was not cancelled with runEvery's")
	}

	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("runEvery did not return after the job finished")
	}
	if n := runs.Load(); n != 1 {
		t.Errorf("job ran %d times, want 1: no run may start after cancel", n)
	}
	if got := runningJobs(); len(got) != 0 {
		t.Errorf("runningJobs = %v after the job finished, want none", got)
	}
}

// Pins #19: after shutdown starts, no job queries the database, so none is
// left running when main closes it.
func TestJobsStopWhenCancelled(t *testing.T) {
	jobs := map[string]func(context.Context){
		"expire_reservations":   reconcileReservations,
		"abandoned_carts":       detectAbandonedOrders,
		"retry_failed_payments": retryFailedPayments,
		"daily_digest":          generateDigest,
		"cleanup_old_events":    cleanupOldEvents,
	}
	for name, job := range jobs {
		t.Run(name, func(t *testing.T) {
			mockDB(t) // any SQL fails the test
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			job(ctx)
		})
	}
}

// expire_reservations stops between reservations once shutdown starts, and
// leaves the rest active for the next run.
func TestExpireReservationsStopsMidLoop(t *testing.T) {
	mock := mockDB(t)
	mock.ExpectQuery(expiredList).WillReturnRows(orphans(1, 2, 3))
	beginExpiry(mock, 1)
	mock.ExpectQuery(expiredClaim).WithArgs(1).
		WillReturnRows(sqlmock.NewRows([]string{"product_id", "quantity"}).AddRow("p1", 2))
	// Shutdown starts while the first stock update runs
	mock.ExpectExec(sqlText("UPDATE products")).WithArgs(2, "p1").
		WillDelayFor(100 * time.Millisecond).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectRollback()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	start := time.Now()
	expireReservations(ctx)

	if waited := time.Since(start); waited > 500*time.Millisecond {
		t.Errorf("took %s, want it to stop when cancelled", waited)
	}
	if !strings.Contains(logs.String(), "2 reservations left for the next run") {
		t.Errorf("logs = %q, want the loop to stop before reservation 2", logs.String())
	}
	// The rolled-back transaction may finish just after the job returns
	for deadline := time.Now().Add(time.Second); mock.ExpectationsWereMet() != nil && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
}

// Pins #19: the scheduler waits for running jobs, but not past the bound.
func TestWaitTimeout(t *testing.T) {
	tests := []struct {
		name    string
		jobTime time.Duration
		want    bool
	}{
		{"job finishes in time", 0, true},
		{"job outlasts the bound", time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				time.Sleep(tt.jobTime)
			}()
			start := time.Now()
			if got := waitTimeout(&wg, 100*time.Millisecond); got != tt.want {
				t.Errorf("waitTimeout = %v, want %v", got, tt.want)
			}
			if waited := time.Since(start); waited > 500*time.Millisecond {
				t.Errorf("waited %s, want at most the 100ms bound", waited)
			}
			wg.Wait()
		})
	}
}

func TestRunEveryRepeats(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs atomic.Int32
	done := make(chan struct{})
	go func() {
		runEvery(ctx, 5*time.Millisecond, "test", func(context.Context) { runs.Add(1) })
		close(done)
	}()

	deadline := time.After(2 * time.Second)
	for runs.Load() < 3 {
		select {
		case <-deadline:
			t.Fatalf("ran %d times in 2s, want at least 3", runs.Load())
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	<-done
	after := runs.Load()
	time.Sleep(20 * time.Millisecond)
	if runs.Load() != after {
		t.Errorf("job ran after runEvery returned")
	}
}

// Each expired reservation is claimed with a conditional UPDATE before its
// stock is returned, so overlapping runs return it once. Errors roll back
// that reservation and the run moves on.
func TestExpireReservations(t *testing.T) {
	claim := expiredClaim
	release := sqlText("UPDATE products SET reserved = GREATEST(reserved - $1, 0)")
	claimed := func(product string, qty int) *sqlmock.Rows {
		return sqlmock.NewRows([]string{"product_id", "quantity"}).AddRow(product, qty)
	}
	tests := []struct {
		name  string
		setup func(mock sqlmock.Sqlmock)
		want  string // expected log line
	}{
		{
			name: "returns the stock of each reservation",
			setup: func(mock sqlmock.Sqlmock) {
				for _, r := range []struct {
					id      int
					product string
					qty     int
				}{{1, "p1", 2}, {2, "p2", 1}} {
					beginExpiry(mock, r.id)
					mock.ExpectQuery(claim).WithArgs(r.id).WillReturnRows(claimed(r.product, r.qty))
					mock.ExpectExec(release).WithArgs(r.qty, r.product).WillReturnResult(sqlmock.NewResult(0, 1))
					mock.ExpectCommit()
				}
			},
			want: "Expired 2 reservations with no order",
		},
		{
			name: "already expired by another run is skipped",
			setup: func(mock sqlmock.Sqlmock) {
				beginExpiry(mock, 1)
				mock.ExpectQuery(claim).WithArgs(1).WillReturnRows(sqlmock.NewRows([]string{"product_id", "quantity"}))
				mock.ExpectRollback()
				beginExpiry(mock, 2)
				mock.ExpectQuery(claim).WithArgs(2).WillReturnRows(claimed("p2", 1))
				mock.ExpectExec(release).WithArgs(1, "p2").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			},
			want: "Expired 1 reservations with no order",
		},
		{
			name: "failed stock update rolls back and moves on",
			setup: func(mock sqlmock.Sqlmock) {
				beginExpiry(mock, 1)
				mock.ExpectQuery(claim).WithArgs(1).WillReturnRows(claimed("p1", 2))
				mock.ExpectExec(release).WithArgs(2, "p1").WillReturnError(errors.New("db down"))
				mock.ExpectRollback()
				beginExpiry(mock, 2)
				mock.ExpectQuery(claim).WithArgs(2).WillReturnRows(claimed("p2", 1))
				mock.ExpectExec(release).WithArgs(1, "p2").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			},
			want: "reservation 1: db down",
		},
		{
			name: "failed claim and failed commit are logged",
			setup: func(mock sqlmock.Sqlmock) {
				beginExpiry(mock, 1)
				mock.ExpectQuery(claim).WithArgs(1).WillReturnError(errors.New("lock timeout"))
				mock.ExpectRollback()
				beginExpiry(mock, 2)
				mock.ExpectQuery(claim).WithArgs(2).WillReturnRows(claimed("p2", 1))
				mock.ExpectExec(release).WithArgs(1, "p2").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit().WillReturnError(errors.New("serialization failure"))
			},
			want: "reservation 2: serialization failure",
		},
		{
			// No claim runs for reservation 1: sqlmock fails any statement
			// not expected
			name: "failed order lock rolls back and moves on",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				mock.ExpectExec(orderLock).WithArgs(1).WillReturnError(errors.New("deadlock detected"))
				mock.ExpectRollback()
				beginExpiry(mock, 2)
				mock.ExpectQuery(claim).WithArgs(2).WillReturnRows(claimed("p2", 1))
				mock.ExpectExec(release).WithArgs(1, "p2").WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			},
			want: "reservation 1: deadlock detected",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			mock.ExpectQuery(expiredList).WillReturnRows(orphans(1, 2))
			tt.setup(mock)
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(io.Discard) })

			expireReservations(context.Background())

			if !strings.Contains(logs.String(), tt.want) {
				t.Errorf("logs = %q, want %q", logs.String(), tt.want)
			}
		})
	}
}

func TestExpireReservationsQueryErrors(t *testing.T) {
	tests := []struct {
		name string
		rows func(mock sqlmock.Sqlmock)
	}{
		{"query fails", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(expiredList).WillReturnError(errors.New("db down"))
		}},
		{"scan fails", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(expiredList).WillReturnRows(
				sqlmock.NewRows([]string{"id", "orphaned"}).AddRow("not-a-number", true))
		}},
		{"row error", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(expiredList).WillReturnRows(
				orphans(1).RowError(0, errors.New("connection reset")))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			tt.rows(mock)
			// Nothing else may run: sqlmock fails any statement not expected
			expireReservations(context.Background())
		})
	}
}

// #134: a reservation whose order exists is held, unless the order is still
// pending 2 hours after it was created. The list asks only for expirable
// reservations, and the claim checks again. Here reservation 2 is no longer
// expirable by the time of its claim, so the claim takes nothing and it stays
// active. sqlmock runs no SQL. The condition itself was checked against
// Postgres 16.
func TestExpireReservationsOnlyExpirable(t *testing.T) {
	mock := mockDB(t)
	mock.ExpectQuery(expiredList).WillReturnRows(orphans(1, 2))
	beginExpiry(mock, 1)
	mock.ExpectQuery(expiredClaim).WithArgs(1).
		WillReturnRows(sqlmock.NewRows([]string{"product_id", "quantity"}).AddRow("p1", 2))
	mock.ExpectExec(sqlText("UPDATE products SET reserved = GREATEST(reserved - $1, 0)")).WithArgs(2, "p1").
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	beginExpiry(mock, 2)
	mock.ExpectQuery(expiredClaim).WithArgs(2).WillReturnRows(sqlmock.NewRows([]string{"product_id", "quantity"}))
	mock.ExpectRollback()
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(io.Discard) })

	expireReservations(context.Background())

	if !strings.Contains(logs.String(), "Expired 1 reservations with no order") {
		t.Errorf("logs = %q, want 1 expired", logs.String())
	}
}

// #134: the backstop's expiries, of orders still pending 2 hours after they
// were created, are counted apart from those with no order row and logged as
// a warning about abandoned_carts. Only claimed reservations count.
func TestExpireReservationsBackstop(t *testing.T) {
	const warning = "WARNING: Expired %d reservations of orders pending over 120 minutes: abandoned_carts may be failing"
	type listed struct {
		id       int
		orphaned bool
		claimed  bool
	}
	tests := []struct {
		name     string
		listed   []listed
		wantLogs []string
		notLogs  []string
	}{
		{
			name:     "counts each kind apart",
			listed:   []listed{{1, true, true}, {2, false, true}, {3, false, true}, {4, true, true}},
			wantLogs: []string{"Expired 2 reservations with no order", fmt.Sprintf(warning, 2)},
		},
		{
			name:     "only the backstop's",
			listed:   []listed{{2, false, true}},
			wantLogs: []string{fmt.Sprintf(warning, 1)},
			notLogs:  []string{"with no order"},
		},
		{
			name:    "a backstop claim that takes nothing is not counted",
			listed:  []listed{{1, true, true}, {2, false, false}},
			notLogs: []string{"WARNING"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			rows := sqlmock.NewRows([]string{"id", "orphaned"})
			for _, r := range tt.listed {
				rows.AddRow(r.id, r.orphaned)
			}
			mock.ExpectQuery(expiredList).WillReturnRows(rows)
			for _, r := range tt.listed {
				beginExpiry(mock, r.id)
				claim := sqlmock.NewRows([]string{"product_id", "quantity"})
				if !r.claimed {
					mock.ExpectQuery(expiredClaim).WithArgs(r.id).WillReturnRows(claim)
					mock.ExpectRollback()
					continue
				}
				mock.ExpectQuery(expiredClaim).WithArgs(r.id).WillReturnRows(claim.AddRow("p1", 1))
				mock.ExpectExec(sqlText("UPDATE products SET reserved = GREATEST(reserved - $1, 0)")).WithArgs(1, "p1").
					WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			}
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(io.Discard) })

			expireReservations(context.Background())

			for _, want := range tt.wantLogs {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("logs = %q, want %q", logs.String(), want)
				}
			}
			for _, not := range tt.notLogs {
				if strings.Contains(logs.String(), not) {
					t.Errorf("logs = %q, want no %q", logs.String(), not)
				}
			}
		})
	}
}

// #134: each run settles the active reservations of orders that have moved
// on. A shipped or delivered order's go to inventory's /fulfil and a
// cancelled order's to /release, as the scheduler. The log counts the
// reservations inventory says it claimed, not the calls, so a call that
// finds them already settled adds nothing. A call that fails is logged and
// left for the next run.
func TestSettleReservations(t *testing.T) {
	settle := sqlText("SELECT DISTINCT r.order_id, o.status FROM reservations r JOIN orders o ON o.id = r.order_id") +
		".*" + sqlText("WHERE r.status = 'active' AND o.status IN ('shipped', 'delivered', 'cancelled')")
	type reply struct{ code, settled int }
	tests := []struct {
		name      string
		orders    [][2]interface{} // order id, status
		replies   map[int]reply    // by order id. Default: 200, 1 settled
		body      string           // when set, every reply's body in place of the JSON
		want      []string         // inventory calls, as "path order"
		wantLogs  string
		notLogs   string
		noSettled bool // no "Settled" line at all
	}{
		{
			name:     "fulfils shipped and delivered, releases cancelled",
			orders:   [][2]interface{}{{1, "shipped"}, {2, "delivered"}, {3, "cancelled"}},
			replies:  map[int]reply{1: {http.StatusOK, 2}},
			want:     []string{"/fulfil 1", "/fulfil 2", "/release 3"},
			wantLogs: "Settled reservations: 3 fulfilled, 1 released",
		},
		{
			name:     "counts what inventory claimed, not the calls",
			orders:   [][2]interface{}{{1, "shipped"}, {2, "delivered"}},
			replies:  map[int]reply{1: {http.StatusOK, 0}},
			want:     []string{"/fulfil 1", "/fulfil 2"},
			wantLogs: "Settled reservations: 1 fulfilled, 0 released",
		},
		{
			name:      "nothing claimed, nothing logged",
			orders:    [][2]interface{}{{1, "shipped"}},
			replies:   map[int]reply{1: {http.StatusOK, 0}},
			want:      []string{"/fulfil 1"},
			noSettled: true,
		},
		{
			name:     "a failed call is logged and the rest go on",
			orders:   [][2]interface{}{{1, "shipped"}, {2, "delivered"}},
			replies:  map[int]reply{1: {http.StatusInternalServerError, 0}},
			want:     []string{"/fulfil 1", "/fulfil 2"},
			wantLogs: "/fulfil for shipped order #1 failed (status 500)",
		},
		{
			// inventory committed the claim, so it is not a failure, but
			// there is no count to add
			name:      "a 200 whose body cannot be read succeeds uncounted",
			orders:    [][2]interface{}{{1, "shipped"}},
			body:      "not json",
			want:      []string{"/fulfil 1"},
			wantLogs:  "/fulfil for shipped order #1 succeeded (status 200), but its count could not be read",
			notLogs:   "failed",
			noSettled: true,
		},
		{name: "nothing to settle", want: nil, noSettled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			rows := sqlmock.NewRows([]string{"order_id", "status"})
			for _, o := range tt.orders {
				rows.AddRow(o[0], o[1])
			}
			mock.ExpectQuery(settle).WillReturnRows(rows)

			// Answers as inventory's /fulfil and /release do: the count it
			// claimed, under "fulfilled" or "released"
			var mu sync.Mutex
			var got []string
			inventory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					OrderID int `json:"order_id"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				if r.Method != http.MethodPost || r.Header.Get("X-User-Email") != "scheduler" {
					t.Errorf("%s %s as %q, want a POST as the scheduler", r.Method, r.URL.Path, r.Header.Get("X-User-Email"))
				}
				mu.Lock()
				got = append(got, fmt.Sprintf("%s %d", r.URL.Path, req.OrderID))
				mu.Unlock()
				rep, ok := tt.replies[req.OrderID]
				if !ok {
					rep = reply{http.StatusOK, 1}
				}
				w.WriteHeader(rep.code)
				if tt.body != "" {
					io.WriteString(w, tt.body)
					return
				}
				outcome := map[string]string{"/fulfil": "fulfilled", "/release": "released"}[r.URL.Path]
				json.NewEncoder(w).Encode(map[string]int{"order_id": req.OrderID, outcome: rep.settled})
			}))
			t.Cleanup(inventory.Close)
			orig := services
			services = map[string]string{"inventory": inventory.URL}
			t.Cleanup(func() { services = orig })
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(io.Discard) })

			settleReservations(context.Background())

			mu.Lock()
			defer mu.Unlock()
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("inventory calls = %v, want %v", got, tt.want)
			}
			if !strings.Contains(logs.String(), tt.wantLogs) {
				t.Errorf("logs = %q, want %q", logs.String(), tt.wantLogs)
			}
			if tt.notLogs != "" && strings.Contains(logs.String(), tt.notLogs) {
				t.Errorf("logs = %q, want no %q", logs.String(), tt.notLogs)
			}
			if tt.noSettled && strings.Contains(logs.String(), "Settled") {
				t.Errorf("logs = %q, want no Settled line", logs.String())
			}
		})
	}
}

// #134: the expire_reservations job expires first, needing only the
// database, then settles through inventory-service. sqlmock matches the
// queries in order.
func TestReconcileReservations(t *testing.T) {
	mock := mockDB(t)
	mock.ExpectQuery(expiredList).WillReturnRows(orphans())
	mock.ExpectQuery(sqlText("SELECT DISTINCT r.order_id, o.status FROM reservations r")).
		WillReturnRows(sqlmock.NewRows([]string{"order_id", "status"}))
	fakeBackends(t, func(string, int) int { return http.StatusOK })

	reconcileReservations(context.Background())
}

func TestSettleReservationsQueryErrors(t *testing.T) {
	settle := sqlText("SELECT DISTINCT r.order_id, o.status FROM reservations r")
	tests := []struct {
		name string
		rows func(mock sqlmock.Sqlmock)
	}{
		{"query fails", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(settle).WillReturnError(errors.New("db down"))
		}},
		{"scan fails", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(settle).WillReturnRows(sqlmock.NewRows([]string{"order_id", "status"}).AddRow("not-a-number", "shipped"))
		}},
		{"row error", func(mock sqlmock.Sqlmock) {
			mock.ExpectQuery(settle).WillReturnRows(
				sqlmock.NewRows([]string{"order_id", "status"}).AddRow(1, "shipped").RowError(0, errors.New("connection reset")))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			tt.rows(mock)
			calls := fakeBackends(t, func(string, int) int { return http.StatusOK })
			settleReservations(context.Background())
			if n := len(calls()); n != 0 {
				t.Errorf("made %d inventory calls, want none", n)
			}
		})
	}
}

func TestCleanupOldEvents(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{"deletes old events", nil},
		{"delete fails", errors.New("db down")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := mockDB(t)
			e := mock.ExpectExec(sqlText("DELETE FROM order_events WHERE created_at < $1")).WithArgs(sqlmock.AnyArg())
			if tt.err != nil {
				e.WillReturnError(tt.err)
			} else {
				e.WillReturnResult(sqlmock.NewResult(0, 12))
			}
			cleanupOldEvents(context.Background())
		})
	}
}

func TestGenerateDigestAndRetryQueries(t *testing.T) {
	mock := mockDB(t)
	one := func(v interface{}) *sqlmock.Rows { return sqlmock.NewRows([]string{"v"}).AddRow(v) }
	mock.ExpectQuery(sqlText("WHERE status = 'failed' AND created_at > $1")).WithArgs(sqlmock.AnyArg()).WillReturnRows(one(2))
	mock.ExpectQuery(sqlText("FROM orders WHERE created_at >= $1")).WillReturnRows(one(10))
	mock.ExpectQuery(sqlText("FROM orders WHERE status = 'pending'")).WillReturnRows(one(3))
	mock.ExpectQuery(sqlText("WHERE status = 'delivered' AND updated_at >= $1")).WillReturnRows(one(4))
	mock.ExpectQuery(sqlText("FROM payments WHERE status = 'completed'")).WillReturnRows(one(99.5))

	retryFailedPayments(context.Background())
	generateDigest(context.Background())
}
