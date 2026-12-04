package main

// Like telemetry.go, this file is the same in all nine services.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// recordTelemetry makes the global providers keep spans and metrics in
// memory until the test ends. Build the handler under test after calling
// it: otelhttp creates its instruments when it wraps a handler.
func recordTelemetry(t *testing.T) (*tracetest.InMemoryExporter, *sdkmetric.ManualReader) {
	t.Helper()
	spans := tracetest.NewInMemoryExporter()
	metrics := sdkmetric.NewManualReader()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(append([]sdkmetric.Option{sdkmetric.WithReader(metrics)}, meterViews...)...))
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})
	return spans, metrics
}

// routesSeen lists the http.route of each request duration data point, one
// per route and status.
func routesSeen(t *testing.T, reader *sdkmetric.ManualReader) []string {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var routes []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				route, _ := dp.Attributes.Value(attribute.Key("http.route"))
				routes = append(routes, route.AsString())
			}
		}
	}
	return routes
}

func TestTraced(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/livez", false},
		{"/healthz", false},
		{"/dashboard/healthz", false},
		{"/api/orders/healthz", false},
		{"/", true},
		{"/charge", true},
		{"/healthzz", true},
		{"/livez/x", true},
	}
	for _, tt := range tests {
		if got := traced(httptest.NewRequest(http.MethodGet, tt.path, nil)); got != tt.want {
			t.Errorf("traced(%s) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

// A request gets one server span and one data point, both named for the
// route it matched, not its path. Health checks get neither. The handler
// sits behind a middleware, as each service's mux does.
func TestInstrument(t *testing.T) {
	spans, metrics := recordTelemetry(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/livez", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {})
	mux.HandleFunc("/orders/{id}", func(w http.ResponseWriter, r *http.Request) {})
	passThrough := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { next.ServeHTTP(w, r) })
	}
	h := instrument(passThrough(mux))

	for _, path := range []string{"/livez", "/healthz", "/orders/42", "/orders/43"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d, want 200", path, rec.Code)
		}
	}

	got := spans.GetSpans()
	if len(got) != 2 {
		t.Fatalf("got %d spans, want 2, one for each order: %v", len(got), got.Snapshots())
	}
	for _, s := range got {
		if s.Name != "GET /orders/{id}" || s.SpanKind != trace.SpanKindServer {
			t.Errorf("span %q, kind %s, want GET /orders/{id}, server", s.Name, s.SpanKind)
		}
	}
	if routes := routesSeen(t, metrics); len(routes) != 1 || routes[0] != "/orders/{id}" {
		t.Errorf("request duration routes = %q, want just /orders/{id}", routes)
	}
}

// A client span's context goes out in the traceparent header. A health
// check through the transport carries none.
func TestTracedTransport(t *testing.T) {
	spans, _ := recordTelemetry(t)
	headers := make(chan string, 2)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Get("traceparent")
	}))
	defer backend.Close()
	client := &http.Client{Transport: tracedTransport(http.DefaultTransport)}

	ctx, parent := otel.Tracer("test").Start(context.Background(), "parent")
	for _, path := range []string{"/orders", "/healthz"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, backend.URL+path, nil)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	parent.End()

	got := []string{<-headers, <-headers}
	if got[0] == "" || got[1] != "" {
		t.Fatalf("traceparent headers = %q, want one for /orders and none for /healthz", got)
	}
	carried := propagation.TraceContext{}.Extract(context.Background(), propagation.HeaderCarrier{"Traceparent": {got[0]}})
	if id := trace.SpanContextFromContext(carried).TraceID(); id != parent.SpanContext().TraceID() {
		t.Errorf("backend got trace %s, want the caller's %s", id, parent.SpanContext().TraceID())
	}
	if n := len(spans.GetSpans()); n != 2 {
		t.Errorf("got %d spans, want the parent and one client span", n)
	}
}

// No exported span holds a path, query, client address or user agent, so
// no email or IP in them reaches New Relic.
func TestRedactingExporter(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(redactingExporter{spans})))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer backend.Close()
	client := &http.Client{Transport: tracedTransport(http.DefaultTransport)}
	h := instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, backend.URL+r.URL.RequestURI(), nil)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}))

	req := httptest.NewRequest(http.MethodGet, "/balance/alice@example.com?recipient=alice@example.com", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	req.Header.Set("User-Agent", "alice-browser")
	h.ServeHTTP(httptest.NewRecorder(), req)

	got := spans.GetSpans()
	if len(got) != 2 {
		t.Fatalf("got %d spans, want a server and a client span", len(got))
	}
	for _, s := range got {
		for _, kv := range s.Attributes {
			v := kv.Value.Emit()
			if redacted[kv.Key] || strings.Contains(v, "alice") || strings.Contains(v, "203.0.113.7") {
				t.Errorf("%s span keeps %s = %s", s.SpanKind, kv.Key, v)
			}
		}
		if len(s.Attributes) == 0 {
			t.Errorf("%s span has no attributes left, want the method and status", s.SpanKind)
		}
	}
}

// An error's text never leaves a span, in an event or the status, since it
// can hold a URL with an email in it.
func TestRedactingExporterErrors(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(redactingExporter{spans})))
	t.Cleanup(func() { otel.SetTracerProvider(tracenoop.NewTracerProvider()) })

	err := &url.Error{Op: "Get", URL: "http://payment-service:8083/balance/alice@example.com", Err: errors.New("context deadline exceeded")}
	_, span := otel.Tracer("test").Start(context.Background(), "call")
	span.RecordError(err, trace.WithStackTrace(true))
	span.SetStatus(codes.Error, err.Error())
	span.End()

	got := spans.GetSpans()
	if len(got) != 1 {
		t.Fatalf("got %d spans, want 1", len(got))
	}
	s := got[0]
	if s.Status.Code != codes.Error || s.Status.Description != "" {
		t.Errorf("status = %v %q, want Error with no description", s.Status.Code, s.Status.Description)
	}
	if len(s.Events) != 1 {
		t.Fatalf("got %d events, want the exception", len(s.Events))
	}
	for _, kv := range s.Events[0].Attributes {
		if strings.Contains(kv.Value.Emit(), "alice") || kv.Key == "exception.stacktrace" {
			t.Errorf("exception event keeps %s = %s", kv.Key, kv.Value.Emit())
		}
	}
}

// The server duration carries no server.address or server.port, so a caller
// can't start new series by changing the Host header.
func TestServerAddressDropped(t *testing.T) {
	_, metrics := recordTelemetry(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/orders", func(w http.ResponseWriter, r *http.Request) {})
	h := instrument(mux)
	for _, host := range []string{"a.example:1234", "b.example:5678"} {
		req := httptest.NewRequest(http.MethodGet, "/orders", nil)
		req.Host = host
		h.ServeHTTP(httptest.NewRecorder(), req)
	}

	var rm metricdata.ResourceMetrics
	if err := metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	points := 0
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			for _, dp := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				points++
				for _, key := range []attribute.Key{"server.address", "server.port"} {
					if v, ok := dp.Attributes.Value(key); ok {
						t.Errorf("server duration keeps %s = %s", key, v.Emit())
					}
				}
			}
		}
	}
	if points != 1 {
		t.Errorf("got %d server duration series, want 1 for both hosts", points)
	}
}

// With the collector down, a request is served at once and the flush gives
// up when its context does. With no endpoint, telemetry is off.
func TestSetupTelemetry(t *testing.T) {
	t.Cleanup(func() {
		otel.SetTracerProvider(tracenoop.NewTracerProvider())
		otel.SetMeterProvider(metricnoop.NewMeterProvider())
	})

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	flush, err := setupTelemetry()
	if err != nil {
		t.Fatalf("without an endpoint: %v", err)
	}
	flush(context.Background())

	// Nothing listens on port 1
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://127.0.0.1:1")
	flush, err = setupTelemetry()
	if err != nil {
		t.Fatal(err)
	}
	h := instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	start := time.Now()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders", nil))
	if rec.Code != http.StatusOK || time.Since(start) > time.Second {
		t.Fatalf("status %d after %s, want 200 at once", rec.Code, time.Since(start))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start = time.Now()
	flush(ctx)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("flush took %s with the collector down, want it to stop with its context", took)
	}
}
