package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/DimaGlobin/reservations/internal/telemetry"
)

func TestTelemetryContract(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(sdkmetric.NewView(
		sdkmetric.Instrument{Name: "http.server.request.duration"},
		sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: telemetry.DurationBuckets}},
	))))

	h := newHandler(nil) // /admin/chaos и /healthz не ходят в БД
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/admin/chaos", strings.NewReader(`{"tail_ratio":0,"tail_delay_min_ms":0,"tail_delay_max_ms":0}`)),
		httptest.NewRequest(http.MethodGet, "/healthz", nil),
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: status %d", r.Method, r.URL.Path, w.Code)
		}
	}

	got := spans.GetSpans()
	if len(got) != 1 {
		t.Fatalf("want 1 span (probe filtered), got %d", len(got))
	}
	if got[0].Name != "POST /admin/chaos" {
		t.Errorf("span name = %q", got[0].Name)
	}
	if !slices.ContainsFunc(got[0].Attributes, func(kv attribute.KeyValue) bool {
		return kv.Key == "http.route" && kv.Value.AsString() == "/admin/chaos"
	}) {
		t.Errorf("no http.route on span: %v", got[0].Attributes)
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "http.server.request.duration" {
				continue
			}
			dp := m.Data.(metricdata.Histogram[float64]).DataPoints[0]
			if !slices.Equal(dp.Bounds, telemetry.DurationBuckets) {
				t.Errorf("buckets = %v", dp.Bounds)
			}
			if v, ok := dp.Attributes.Value("http.route"); !ok || v.AsString() != "/admin/chaos" {
				t.Errorf("metric http.route = %v, %v", v, ok)
			}
			return
		}
	}
	t.Fatal("metric http.server.request.duration not found")
}
