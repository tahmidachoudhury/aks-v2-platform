package main

import (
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
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel/trace"
)

const testSecret = "test-secret"

func TestMain(m *testing.M) {
	// The subprocess in TestMainRefusesToStart runs main itself
	if os.Getenv("GATEWAY_TEST_RUN_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	log.SetOutput(io.Discard)
	jwtSecret = []byte(testSecret)
	os.Exit(m.Run())
}

func token(t *testing.T, claims jwt.MapClaims, secret string) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(secret))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return s
}

func validToken(t *testing.T) string {
	return token(t, jwt.MapClaims{"sub": "alice@example.com", "role": "customer", "exp": time.Now().Add(time.Hour).Unix()}, testSecret)
}

func setTrustedProxies(t *testing.T, cidrs ...string) {
	t.Helper()
	orig := trustedProxies
	trustedProxies = nil
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		trustedProxies = append(trustedProxies, n)
	}
	t.Cleanup(func() { trustedProxies = orig })
}

// seen is what a fake backend received.
type seen struct {
	Path  string
	Query string
	User  string
	Role  string
}

// fakeBackend records each request and answers 200 with what it saw.
func fakeBackend(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(seen{
			Path:  r.URL.Path,
			Query: r.URL.RawQuery,
			User:  r.Header.Get("X-User-Email"),
			Role:  r.Header.Get("X-User-Role"),
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// keepRoutes puts back the routes, proxies and transport that newMux sets
// when the test ends.
func keepRoutes(t *testing.T) {
	t.Helper()
	origRoutes, origProxies, origUpstream := routes, proxies, upstream
	t.Cleanup(func() { routes, proxies, upstream = origRoutes, origProxies, origUpstream })
}

// routeAllTo points every route at one backend, built the way main builds them.
func routeAllTo(t *testing.T, backendURL string) {
	t.Helper()
	for _, v := range []string{"ORDER_SERVICE_URL", "INVENTORY_SERVICE_URL", "PAYMENT_SERVICE_URL", "NOTIFICATION_SERVICE_URL", "SHIPPING_SERVICE_URL"} {
		t.Setenv(v, backendURL)
	}
	keepRoutes(t)
	routes = newRoutes(backendURL)
	if _, err := newMux(backendURL); err != nil {
		t.Fatal(err)
	}
}

// The settings main exits without, as key=value
var requiredEnv = []string{
	"JWT_SECRET=x",
	"ORDER_SERVICE_URL=http://order-service:8081",
	"INVENTORY_SERVICE_URL=http://inventory-service:8082",
	"PAYMENT_SERVICE_URL=http://payment-service:8083",
	"NOTIFICATION_SERVICE_URL=http://notification-service:8084",
	"SHIPPING_SERVICE_URL=http://shipping-service:8085",
	"DASHBOARD_SERVICE_URL=http://dashboard-api:8086",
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

// Pins #125 and #18: the gateway exits on startup when JWT_SECRET or a service
// URL is unset or empty, rather than falling back to a built-in value.
func TestMainRefusesToStart(t *testing.T) {
	type test struct {
		name    string
		env     []string
		wantLog string
	}
	tests := []test{
		{"JWT_SECRET empty", append(withoutEnv("JWT_SECRET"), "JWT_SECRET="), "JWT_SECRET is required"},
		// With every setting, main gets past the checks and stops at the next bad one
		{"all set", append(withoutEnv(""), "TRUSTED_PROXIES=not-a-cidr"), "invalid TRUSTED_PROXIES"},
		// P9-12: the gateway starts without ADMIN_PASSWORD, but says no one gets admin
		{"ADMIN_PASSWORD unset", append(withoutEnv(""), "ADMIN_EMAILS=root@example.com", "TRUSTED_PROXIES=not-a-cidr"), "ADMIN_PASSWORD is unset, so no login gets role admin"},
	}
	for _, kv := range requiredEnv {
		key, _, _ := strings.Cut(kv, "=")
		tests = append(tests, test{key + " unset", withoutEnv(key), key + " is required"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// If main ever starts serving instead, the timeout kills it and the test fails
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$")
			for _, kv := range os.Environ() {
				key, _, _ := strings.Cut(kv, "=")
				if !strings.HasSuffix(key, "_SERVICE_URL") && !strings.HasPrefix(key, "ADMIN_") && key != "JWT_SECRET" && key != "TRUSTED_PROXIES" {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, "GATEWAY_TEST_RUN_MAIN=1", "PORT=0", "REDIS_URL=")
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

// Pins #128: the rate-limit key is the peer address without its port, and
// X-Forwarded-For counts only when the peer is a trusted proxy.
func TestClientIP(t *testing.T) {
	tests := []struct {
		name       string
		trusted    []string
		remoteAddr string
		xff        []string
		realIP     string
		want       string
	}{
		{name: "port is dropped", remoteAddr: "203.0.113.7:51000", want: "203.0.113.7"},
		{name: "new connection, same key", remoteAddr: "203.0.113.7:51001", want: "203.0.113.7"},
		{name: "ipv6 peer", remoteAddr: "[2001:db8::1]:443", want: "2001:db8::1"},
		{name: "address without port", remoteAddr: "203.0.113.7", want: "203.0.113.7"},
		{name: "XFF ignored from an untrusted peer", remoteAddr: "203.0.113.7:51000", xff: []string{"198.51.100.1"}, want: "203.0.113.7"},
		{name: "XFF ignored with no trusted proxies", trusted: nil, remoteAddr: "10.0.0.5:51000", xff: []string{"198.51.100.1"}, want: "10.0.0.5"},
		{name: "X-Real-IP ignored", remoteAddr: "203.0.113.7:51000", realIP: "198.51.100.1", want: "203.0.113.7"},
		{name: "trusted peer, client from XFF", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000", xff: []string{"203.0.113.7"}, want: "203.0.113.7"},
		{
			name: "spoofed left-hand entries are ignored", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000",
			xff: []string{"1.1.1.1, 2.2.2.2, 203.0.113.7"}, want: "203.0.113.7",
		},
		{
			name: "trusted hops on the right are skipped", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000",
			xff: []string{"1.1.1.1, 203.0.113.7, 10.0.0.9"}, want: "203.0.113.7",
		},
		{
			name: "several XFF headers are read as one list", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000",
			xff: []string{"1.1.1.1", "203.0.113.7"}, want: "203.0.113.7",
		},
		{name: "trusted peer without XFF", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000", want: "10.0.0.5"},
		{
			name: "every hop trusted gives the left-most", trusted: []string{"10.0.0.0/8"}, remoteAddr: "10.0.0.5:51000",
			xff: []string{"10.0.0.1, 10.0.0.2"}, want: "10.0.0.1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTrustedProxies(t, tt.trusted...)
			req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
			req.RemoteAddr = tt.remoteAddr
			for _, v := range tt.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if tt.realIP != "" {
				req.Header.Set("X-Real-IP", tt.realIP)
			}
			if got := clientIP(req); got != tt.want {
				t.Errorf("clientIP = %q, want %q", got, tt.want)
			}
		})
	}
}

// Pins #128 end to end: a client cannot reset its limit by sending a new
// X-Forwarded-For or opening a new connection.
func TestRateLimit(t *testing.T) {
	mr := miniredis.RunT(t)
	orig := redisClient
	redisClient = redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() {
		redisClient.Close()
		redisClient = orig
	})
	setTrustedProxies(t)
	routeAllTo(t, fakeBackend(t).URL)
	auth := "Bearer " + validToken(t)

	send := func(remoteAddr, xff string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
		req.RemoteAddr = remoteAddr
		req.Header.Set("X-Forwarded-For", xff)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		handleProxy(rec, req)
		return rec.Code
	}

	for i := 0; i < 100; i++ {
		// A new port and a new forged address on every request
		addr := fmt.Sprintf("203.0.113.7:%d", 40000+i)
		if code := send(addr, fmt.Sprintf("198.51.100.%d", i)); code != http.StatusOK {
			t.Fatalf("request %d: status %d, want 200", i+1, code)
		}
	}
	if code := send("203.0.113.7:65000", "192.0.2.200"); code != http.StatusTooManyRequests {
		t.Errorf("request 101: status %d, want 429", code)
	}
	if code := send("203.0.113.8:65000", ""); code != http.StatusOK {
		t.Errorf("another client: status %d, want 200", code)
	}
	if ttl := mr.TTL("rate:203.0.113.7"); ttl <= 0 || ttl > time.Minute {
		t.Errorf("rate key TTL = %s, want up to a minute", ttl)
	}
}

func TestHandleProxy(t *testing.T) {
	backend := fakeBackend(t)
	routeAllTo(t, backend.URL)
	tok := validToken(t)

	tests := []struct {
		name      string
		method    string
		path      string
		auth      string
		spoof     bool // client sends its own identity headers
		want      int
		wantSeen  seen
		checkSeen bool
	}{
		{name: "no token", path: "/api/orders/", want: http.StatusUnauthorized},
		{name: "prefix is stripped", path: "/api/orders/42", auth: tok, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/42", User: "alice@example.com", Role: "customer"}},
		{name: "bare prefix becomes /", path: "/api/orders", auth: tok, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/", User: "alice@example.com", Role: "customer"}},
		{name: "query is kept", path: "/api/orders/?status=shipped", auth: tok, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/", Query: "status=shipped", User: "alice@example.com", Role: "customer"}},
		// #126: only the gateway sets the identity headers
		{name: "spoofed identity replaced by the token's", path: "/api/payments/ledger", auth: tok, spoof: true, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/ledger", User: "alice@example.com", Role: "customer"}},
		{name: "spoofed identity dropped on a public path", path: "/api/shipping/webhook", spoof: true, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/webhook"}},
		{name: "backend health check is public", path: "/api/inventory/healthz", want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/healthz"}},
		// #122: dashboard-api serves under /dashboard
		{name: "dashboard keeps its /dashboard prefix", path: "/api/dashboard/summary", auth: tok, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/dashboard/summary", User: "alice@example.com", Role: "customer"}},
		{name: "dashboard nested path", path: "/api/dashboard/shipping/overview", auth: tok, want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/dashboard/shipping/overview", User: "alice@example.com", Role: "customer"}},
		{name: "dashboard health check", path: "/api/dashboard/healthz", want: http.StatusOK, checkSeen: true,
			wantSeen: seen{Path: "/dashboard/healthz"}},
		// #129: the dashboard data needs a token like any other route
		{name: "dashboard data without a token", path: "/api/dashboard/summary", want: http.StatusUnauthorized},
		{name: "unknown route", path: "/api/unknown/x", auth: tok, want: http.StatusNotFound},
		{name: "prefix needs a / boundary", path: "/api/ordersfoo", auth: tok, want: http.StatusNotFound},
		{name: "prefix needs a / boundary, nested", path: "/api/ordersfoo/42", auth: tok, want: http.StatusNotFound},
		{name: "dashboard prefix needs a / boundary", path: "/api/dashboardx/summary", auth: tok, want: http.StatusNotFound},
		{name: "bad token", path: "/api/orders/", auth: "garbage", want: http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := tt.method
			if method == "" {
				method = http.MethodGet
			}
			req := httptest.NewRequest(method, tt.path, nil)
			if tt.auth != "" {
				req.Header.Set("Authorization", "Bearer "+tt.auth)
			}
			if tt.spoof {
				req.Header.Set("X-User-Email", "admin@example.com")
				req.Header.Set("X-User-Role", "admin")
			}
			rec := httptest.NewRecorder()
			handleProxy(rec, req)

			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			if tt.checkSeen {
				var got seen
				if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
					t.Fatalf("decode backend echo: %v", err)
				}
				if got != tt.wantSeen {
					t.Errorf("backend saw %+v, want %+v", got, tt.wantSeen)
				}
			}
		})
	}
}

// Pins #128: the backend sees the client's X-Forwarded-For chain with the
// peer IP appended and no port, so the chain trusted proxies built survives.
func TestHandleProxyForwardedFor(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("X-Forwarded-For"))
	}))
	t.Cleanup(backend.Close)
	routeAllTo(t, backend.URL)

	tests := []struct {
		name string
		xff  []string // X-Forwarded-For lines the client sends
		want string
	}{
		{"no header", nil, "192.0.2.1"},
		{"one hop", []string{"203.0.113.7"}, "203.0.113.7, 192.0.2.1"},
		{"chain", []string{"203.0.113.7, 10.0.0.2"}, "203.0.113.7, 10.0.0.2, 192.0.2.1"},
		{"repeated header", []string{"203.0.113.7", "10.0.0.2"}, "203.0.113.7, 10.0.0.2, 192.0.2.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// httptest.NewRequest's peer is 192.0.2.1:1234
			req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
			req.Header.Set("Authorization", "Bearer "+validToken(t))
			for _, v := range tt.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			rec := httptest.NewRecorder()
			handleProxy(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", rec.Code, rec.Body)
			}
			if got := rec.Body.String(); got != tt.want {
				t.Errorf("backend saw X-Forwarded-For %q, want %q", got, tt.want)
			}
		})
	}
}

func TestHandleProxyUpstreamDown(t *testing.T) {
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()
	routeAllTo(t, down.URL)

	req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	rec := httptest.NewRecorder()
	handleProxy(rec, req)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"service unavailable"`) {
		t.Errorf("got %d %s, want 502 service unavailable", rec.Code, rec.Body)
	}
}

// #254: a backend at zero pods drops the connect rather than refusing it.
// The gateway gives up after dialTimeout and answers 502 itself, instead of
// waiting out Go's default 30 s dial and its own write deadline.
func TestHandleProxyBackendUnreachable(t *testing.T) {
	// 198.18.0.0/15 is for benchmarking and routes nowhere, so a connect to
	// it hangs on most networks. Skip on one that refuses it at once.
	const blackhole = "198.18.0.254:80"
	var netErr net.Error
	if c, err := net.DialTimeout("tcp", blackhole, 200*time.Millisecond); err == nil {
		c.Close()
		t.Skipf("%s accepted a connection here", blackhole)
	} else if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Skipf("%s does not hang here: %v", blackhole, err)
	}
	routeAllTo(t, "http://"+blackhole)

	req := httptest.NewRequest(http.MethodPost, "/api/payments/charge", nil)
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	rec := httptest.NewRecorder()
	start := time.Now()
	handleProxy(rec, req)
	took := time.Since(start)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"service unavailable"`) {
		t.Errorf("got %d %s, want 502 service unavailable", rec.Code, rec.Body)
	}
	if took > dialTimeout+2*time.Second {
		t.Errorf("took %s, want about %s", took.Round(time.Millisecond), dialTimeout)
	}
}

// #254: the proxy gives up on a backend in time for its 502 to get out
// before the server's write deadline drops the connection. This covers the
// dial even where TestHandleProxyBackendUnreachable skips.
func TestProxyTimeouts(t *testing.T) {
	dial, header := dialer.Timeout, newTransport().ResponseHeaderTimeout
	if dial <= 0 || dial > 5*time.Second {
		t.Errorf("dial timeout = %s, want a few seconds", dial)
	}
	if header <= 0 || dial+header >= writeTimeout {
		t.Errorf("dial %s plus header wait %s does not fit in the %s write deadline", dial, header, writeTimeout)
	}
}

// #254: each route gets one proxy, built once, and all share one transport.
func TestProxiesShareTransport(t *testing.T) {
	routeAllTo(t, fakeBackend(t).URL)
	if len(proxies) != len(routes) {
		t.Fatalf("%d proxies for %d routes", len(proxies), len(routes))
	}
	for prefix, p := range proxies {
		if p.Transport != upstream {
			t.Errorf("route %s does not use the shared transport", prefix)
		}
	}
}

// Pins #122: the dashboard route targets dashboard-api's /dashboard paths.
func TestNewRoutes(t *testing.T) {
	for _, kv := range requiredEnv {
		key, value, _ := strings.Cut(kv, "=")
		t.Setenv(key, value)
	}
	got := newRoutes("http://dashboard-api:8086")
	want := map[string]string{
		"/api/orders":        "http://order-service:8081",
		"/api/inventory":     "http://inventory-service:8082",
		"/api/payments":      "http://payment-service:8083",
		"/api/notifications": "http://notification-service:8084",
		"/api/shipping":      "http://shipping-service:8085",
		"/api/dashboard":     "http://dashboard-api:8086/dashboard",
	}
	if len(got) != len(want) {
		t.Errorf("got %d routes, want %d: %v", len(got), len(want), got)
	}
	for prefix, target := range want {
		if got[prefix] != target {
			t.Errorf("routes[%q] = %q, want %q", prefix, got[prefix], target)
		}
	}
}

// Pins #129: GET / serves the dashboard page from dashboard-api without a
// token. Every other path still goes through the JWT check.
func TestMux(t *testing.T) {
	backend := fakeBackend(t)
	routeAllTo(t, backend.URL)
	mux, err := newMux(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		method   string
		path     string
		want     int
		wantPath string // path the backend saw, if it was called
	}{
		{"dashboard page without a token", http.MethodGet, "/", http.StatusOK, "/"},
		{"other methods on / need a token", http.MethodPost, "/", http.StatusUnauthorized, ""},
		{"other pages need a token", http.MethodGet, "/index.html", http.StatusUnauthorized, ""},
		{"livez", http.MethodGet, "/livez", http.StatusOK, ""},
		{"healthz", http.MethodGet, "/healthz", http.StatusOK, ""},
		{"login is public", http.MethodGet, "/auth/login", http.StatusMethodNotAllowed, ""},
		{"api needs a token", http.MethodGet, "/api/orders/", http.StatusUnauthorized, ""},
		// Each prefix is on the mux to name its route. The bare prefix must
		// reach handleProxy, not redirect to the one with a slash.
		{"bare prefix needs a token", http.MethodGet, "/api/orders", http.StatusUnauthorized, ""},
		{"prefix needs a / boundary", http.MethodGet, "/api/ordersfoo", http.StatusUnauthorized, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(tt.method, tt.path, nil))
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			if tt.wantPath != "" {
				var got seen
				json.NewDecoder(rec.Body).Decode(&got)
				if got.Path != tt.wantPath || got.User != "" {
					t.Errorf("backend saw %+v, want path %q and no user", got, tt.wantPath)
				}
			}
		})
	}
}

// A proxied request's span is named for its route, and the backend gets the
// trace context, so its own span joins the trace. A backend health check
// through the gateway is not traced at either end.
func TestProxyTracing(t *testing.T) {
	spans, _ := recordTelemetry(t)
	headers := make(chan string, 2)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get("traceparent")
	}))
	t.Cleanup(backend.Close)
	routeAllTo(t, backend.URL)
	mux, err := newMux(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := instrument(mux)

	for _, path := range []string{"/api/orders/42", "/api/orders/healthz"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+validToken(t))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, rec.Code)
		}
	}

	if got := <-headers; got == "" {
		t.Error("the backend got no traceparent for /api/orders/42")
	}
	if got := <-headers; got != "" {
		t.Errorf("the backend got traceparent %q for a health check, want none", got)
	}
	got := spans.GetSpans()
	if len(got) != 2 {
		t.Fatalf("got %d spans, want a client and a server span", len(got))
	}
	// The client span ends first, inside the server span
	client, server := got[0], got[1]
	if server.Name != "GET /api/orders/" || server.SpanKind != trace.SpanKindServer {
		t.Errorf("server span %q, kind %s, want GET /api/orders/", server.Name, server.SpanKind)
	}
	if client.SpanKind != trace.SpanKindClient || client.Parent.SpanID() != server.SpanContext.SpanID() {
		t.Errorf("client span kind %s, parent %s, want client under %s", client.SpanKind, client.Parent.SpanID(), server.SpanContext.SpanID())
	}
}

// A caller's baggage stops at the gateway. Its traceparent goes on, so the
// backend joins the caller's trace.
func TestDropBaggage(t *testing.T) {
	recordTelemetry(t)
	type got struct{ traceparent, baggage string }
	seen := make(chan got, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- got{r.Header.Get("traceparent"), r.Header.Get("baggage")}
	}))
	t.Cleanup(backend.Close)
	routeAllTo(t, backend.URL)
	mux, err := newMux(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	h := dropBaggage(instrument(mux))

	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	req := httptest.NewRequest(http.MethodGet, "/api/orders/42", nil)
	req.Header.Set("Authorization", "Bearer "+validToken(t))
	req.Header.Set("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	req.Header.Set("baggage", "user=alice@example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}

	g := <-seen
	if g.baggage != "" {
		t.Errorf("the backend got baggage %q, want none", g.baggage)
	}
	if !strings.Contains(g.traceparent, traceID) {
		t.Errorf("the backend got traceparent %q, want the caller's trace %s", g.traceparent, traceID)
	}
}

func TestNewMuxBadURL(t *testing.T) {
	keepRoutes(t)
	routes = nil
	if _, err := newMux("://bad"); err == nil {
		t.Error("newMux accepted an invalid dashboard URL")
	}
	// #254: a bad service URL stops the gateway at startup, naming the route
	routes = map[string]string{"/api/orders": "://bad"}
	if _, err := newMux("http://dashboard-api:8086"); err == nil || !strings.Contains(err.Error(), "route /api/orders") {
		t.Errorf("newMux error = %v, want one naming route /api/orders", err)
	}
}

func TestValidateToken(t *testing.T) {
	future := time.Now().Add(time.Hour).Unix()
	tests := []struct {
		name    string
		header  string
		wantErr bool
	}{
		{name: "missing", header: "", wantErr: true},
		{name: "not bearer", header: "Basic dXNlcjpwYXNz", wantErr: true},
		{name: "bearer only", header: "Bearer", wantErr: true},
		{name: "garbage", header: "Bearer not.a.jwt", wantErr: true},
		{name: "wrong secret", header: "Bearer " + token(t, jwt.MapClaims{"sub": "a", "exp": future}, "other-secret"), wantErr: true},
		{name: "expired", header: "Bearer " + token(t, jwt.MapClaims{"sub": "a", "exp": time.Now().Add(-time.Minute).Unix()}, testSecret), wantErr: true},
		{name: "alg none", header: "Bearer " + unsignedToken(t, jwt.MapClaims{"sub": "a", "exp": future}), wantErr: true},
		{name: "valid", header: "Bearer " + token(t, jwt.MapClaims{"sub": "alice@example.com", "exp": future}, testSecret)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			claims, err := validateToken(req)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && claims["sub"] != "alice@example.com" {
				t.Errorf("sub = %v", claims["sub"])
			}
		})
	}
}

func unsignedToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	s, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestAuthHandlers(t *testing.T) {
	origEmails, origPassword := adminEmails, adminPassword
	adminEmails = parseEmails("root@example.com")
	t.Cleanup(func() { adminEmails, adminPassword = origEmails, origPassword })

	tests := []struct {
		name            string
		handler         http.HandlerFunc
		method          string
		body            string
		noAdminPassword bool // ADMIN_PASSWORD unset, rather than "right-pw"
		want            int
		wantName        string
		wantSub         string // default alice@example.com
		wantRole        string // default customer
	}{
		{name: "login wrong method", handler: handleLogin, method: http.MethodGet, want: http.StatusMethodNotAllowed},
		{name: "login invalid json", handler: handleLogin, method: http.MethodPost, body: `{`, want: http.StatusBadRequest},
		{name: "login", handler: handleLogin, method: http.MethodPost, body: `{"email":"alice@example.com","password":"pw"}`, want: http.StatusOK},
		{name: "register wrong method", handler: handleRegister, method: http.MethodGet, want: http.StatusMethodNotAllowed},
		{name: "register invalid json", handler: handleRegister, method: http.MethodPost, body: `{`, want: http.StatusBadRequest},
		{name: "register without password", handler: handleRegister, method: http.MethodPost, body: `{"email":"alice@example.com"}`, want: http.StatusBadRequest},
		{name: "register without email", handler: handleRegister, method: http.MethodPost, body: `{"password":"pw"}`, want: http.StatusBadRequest},
		{name: "register", handler: handleRegister, method: http.MethodPost, body: `{"email":"alice@example.com","password":"pw","name":"Alice"}`, want: http.StatusCreated, wantName: "Alice"},
		// ADMIN_EMAILS and ADMIN_PASSWORD decide the role, on login and register alike
		{name: "login as an admin email", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com","password":"right-pw"}`, want: http.StatusOK,
			wantSub: "root@example.com", wantRole: "admin"},
		{name: "admin email in another case", handler: handleLogin, method: http.MethodPost, body: `{"email":"Root@Example.com","password":"right-pw"}`, want: http.StatusOK,
			wantSub: "Root@Example.com", wantRole: "admin"},
		{name: "register an admin email", handler: handleRegister, method: http.MethodPost, body: `{"email":"root@example.com","password":"right-pw"}`, want: http.StatusCreated,
			wantSub: "root@example.com", wantRole: "admin"},
		// P9-12: an admin email with any other password gets no token at all.
		// A customer token would own the orders the dashboard creates as admin.
		{name: "admin email, wrong password", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com","password":"wrong-pw"}`, want: http.StatusUnauthorized},
		{name: "admin email, no password", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com"}`, want: http.StatusUnauthorized},
		{name: "admin email, a prefix of the password", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com","password":"right"}`, want: http.StatusUnauthorized},
		{name: "register an admin email, wrong password", handler: handleRegister, method: http.MethodPost, body: `{"email":"root@example.com","password":"wrong-pw"}`, want: http.StatusUnauthorized},
		// With ADMIN_PASSWORD unset no password works, not even an empty one
		{name: "admin email, ADMIN_PASSWORD unset", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com","password":"right-pw"}`, noAdminPassword: true, want: http.StatusUnauthorized},
		{name: "admin email, ADMIN_PASSWORD unset, empty password", handler: handleLogin, method: http.MethodPost, body: `{"email":"root@example.com","password":""}`, noAdminPassword: true, want: http.StatusUnauthorized},
		{name: "register an admin email, ADMIN_PASSWORD unset", handler: handleRegister, method: http.MethodPost, body: `{"email":"root@example.com","password":"right-pw"}`, noAdminPassword: true, want: http.StatusUnauthorized},
		// Other emails are as before: any password, role customer
		{name: "other email with the admin password", handler: handleLogin, method: http.MethodPost, body: `{"email":"alice@example.com","password":"right-pw"}`, want: http.StatusOK},
		{name: "other email, ADMIN_PASSWORD unset", handler: handleLogin, method: http.MethodPost, body: `{"email":"alice@example.com","password":"pw"}`, noAdminPassword: true, want: http.StatusOK},
		{name: "register another email with the admin password", handler: handleRegister, method: http.MethodPost, body: `{"email":"alice@example.com","password":"right-pw","name":"Alice"}`, want: http.StatusCreated, wantName: "Alice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			adminPassword = "right-pw"
			if tt.noAdminPassword {
				adminPassword = ""
			}
			rec := httptest.NewRecorder()
			tt.handler(rec, httptest.NewRequest(tt.method, "/auth/x", strings.NewReader(tt.body)))
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body)
			}
			if tt.want >= 300 {
				if strings.Contains(rec.Body.String(), "token") {
					t.Errorf("refused login returned a token: %s", rec.Body)
				}
				return
			}
			var body struct {
				Token string `json:"token"`
			}
			json.NewDecoder(rec.Body).Decode(&body)

			// The token the gateway issues must pass its own check
			req := httptest.NewRequest(http.MethodGet, "/api/orders/", nil)
			req.Header.Set("Authorization", "Bearer "+body.Token)
			claims, err := validateToken(req)
			if err != nil {
				t.Fatalf("issued token rejected: %v", err)
			}
			wantSub, wantRole := tt.wantSub, tt.wantRole
			if wantSub == "" {
				wantSub, wantRole = "alice@example.com", "customer"
			}
			if claims["sub"] != wantSub || claims["role"] != wantRole {
				t.Errorf("claims = %v, want sub %s and role %s", claims, wantSub, wantRole)
			}
			if tt.wantName != "" && claims["name"] != tt.wantName {
				t.Errorf("name = %v, want %s", claims["name"], tt.wantName)
			}
		})
	}
}

func TestParseEmails(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"a@x.com", []string{"a@x.com"}},
		{" A@x.com , b@x.com,,", []string{"a@x.com", "b@x.com"}},
	}
	for _, tt := range tests {
		got := parseEmails(tt.in)
		if len(got) != len(tt.want) {
			t.Errorf("parseEmails(%q) = %v, want %v", tt.in, got, tt.want)
		}
		for _, e := range tt.want {
			if !got[e] {
				t.Errorf("parseEmails(%q) = %v, missing %s", tt.in, got, e)
			}
		}
	}
}

func TestIsPublicPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/healthz", true},
		{"/auth/login", true},
		{"/api/shipping/webhook", true},
		{"/api/orders/healthz", true},
		{"/api/orders/", false},
		{"/api/shipping/shipments", false},
		{"/api/dashboard/summary", false},
		{"/", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			if got := isPublicPath(tt.path); got != tt.want {
				t.Errorf("isPublicPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

// #19: readiness fails on SIGTERM so the pod leaves the endpoints. Redis is
// reported but never fails readiness: the gateway serves without it.
func TestHandleHealth(t *testing.T) {
	tests := []struct {
		name         string
		shuttingDown bool
		redisURL     string
		redis        string // "none", "up" or "down"
		want         int
		wantStatus   string
		wantRedis    string
	}{
		{"serving", false, "redis://redis:6379", "up", http.StatusOK, "ok", "ok"},
		// Shutting down skips the Redis ping, so the field is absent
		{"shutting down", true, "redis://redis:6379", "up", http.StatusServiceUnavailable, "shutting down", ""},
		{"redis not configured", false, "", "none", http.StatusOK, "ok", "disabled"},
		{"redis down since startup", false, "redis://redis:6379", "none", http.StatusOK, "ok", "degraded"},
		{"redis went down", false, "redis://redis:6379", "down", http.StatusOK, "ok", "degraded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("REDIS_URL", tt.redisURL)
			orig := redisClient
			redisClient = nil
			if tt.redis != "none" {
				mr := miniredis.RunT(t)
				redisClient = redis.NewClient(&redis.Options{Addr: mr.Addr()})
				if tt.redis == "down" {
					mr.Close()
				}
			}
			t.Cleanup(func() {
				if redisClient != nil {
					redisClient.Close()
				}
				redisClient = orig
			})
			shuttingDown.Store(tt.shuttingDown)
			t.Cleanup(func() { shuttingDown.Store(false) })
			rec := httptest.NewRecorder()
			handleHealth(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
			var body map[string]string
			json.NewDecoder(rec.Body).Decode(&body)
			if rec.Code != tt.want || body["status"] != tt.wantStatus || body["redis"] != tt.wantRedis {
				t.Errorf("status = %d %q redis %q, want %d %q redis %q", rec.Code, body["status"], body["redis"], tt.want, tt.wantStatus, tt.wantRedis)
			}
		})
	}
}
