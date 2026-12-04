package main

// This file is the same in all nine services. Change every copy together:
// CI fails if they differ (k8s/apps/README.md, Tracing and metrics).

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// The instrumentation scope of the spans the services start themselves.
// otelhttp names its own.
const tracerName = "order-fulfilment"

// setupTelemetry sends traces and metrics over OTLP/HTTP to the collector in
// OTEL_EXPORTER_OTLP_ENDPOINT. The SDK reads the other OTEL_* variables
// itself: OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES name the service,
// and the sampler is parent-based, always on. Without the endpoint, as in
// docker compose and the tests, nothing is exported, though trace context
// still passes through.
//
// Exports run in the background. While the collector is down they retry,
// then drop the batch and log one line, so a request never waits on them.
// The returned function flushes what is left, for at most 5s.
func setupTelemetry() (func(context.Context), error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	if endpoint == "" {
		log.Println("Telemetry off: OTEL_EXPORTER_OTLP_ENDPOINT is unset")
		return func(context.Context) {}, nil
	}

	ctx := context.Background()
	traces, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(redactingExporter{traces}))
	// One reader every 60s, the default (O9). RED needs only the request
	// duration histograms, which carry the count, so the body size histograms
	// are dropped to keep ingest small.
	mp := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)),
		sdkmetric.WithView(sdkmetric.NewView(
			sdkmetric.Instrument{Name: "http.*.body.size"},
			sdkmetric.Stream{Aggregation: sdkmetric.AggregationDrop{}},
		)),
	)
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	log.Printf("Telemetry exporting to %s", endpoint)

	return func(ctx context.Context) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx)); err != nil {
			log.Printf("telemetry flush error: %v", err)
		}
	}, nil
}

// otelhttp records these on its spans. Each can name a person: a path or
// query can hold an email, such as /balance/{customer_id} or
// ?recipient=, and the caller's address and user agent identify them. The
// span name keeps the route.
var redacted = map[attribute.Key]bool{
	"url.full":            true,
	"url.path":            true,
	"url.query":           true,
	"client.address":      true,
	"user_agent.original": true,
}

// redactingExporter drops the redacted attributes from every span before
// it leaves the service.
type redactingExporter struct{ sdktrace.SpanExporter }

func (e redactingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		out[i] = redactedSpan{s}
	}
	return e.SpanExporter.ExportSpans(ctx, out)
}

type redactedSpan struct{ sdktrace.ReadOnlySpan }

func (s redactedSpan) Attributes() []attribute.KeyValue {
	var kept []attribute.KeyValue
	for _, kv := range s.ReadOnlySpan.Attributes() {
		if !redacted[kv.Key] {
			kept = append(kept, kv)
		}
	}
	return kept
}

// instrument gives each request through h a server span and RED metrics,
// named for the ServeMux pattern it matched, such as "GET /charge", never
// the raw path. otelhttp ignores the operation name when it has the pattern.
func instrument(h http.Handler) http.Handler {
	return otelhttp.NewHandler(h, "", otelhttp.WithFilter(traced))
}

// tracedTransport gives each outbound request a client span and sends the
// trace context in its headers, so the next service joins the trace.
func tracedTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base, otelhttp.WithFilter(traced))
}

// traced is false for health checks, which the kubelet sends every few
// seconds and the dashboard UI every 10s. They get no span and no metrics,
// coming in or, through the gateway, going out.
func traced(r *http.Request) bool {
	return r.URL.Path != "/livez" && !strings.HasSuffix(r.URL.Path, "/healthz")
}
