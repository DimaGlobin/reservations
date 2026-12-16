package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/DimaGlobin/reservations/internal/chaos"
	"github.com/DimaGlobin/reservations/internal/telemetry"
)

func TestChaosConfig(t *testing.T) {
	previous := chaos.Get()
	t.Cleanup(func() { chaos.Set(previous) })
	h := newHandler(nil)
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/admin/chaos", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	valid := chaos.Config{TailRatio: 0.02, MinDelay: 800 * time.Millisecond, MaxDelay: 3 * time.Second}
	w := post(`{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}`)
	if got := chaos.Get(); w.Code != http.StatusOK || got != valid {
		t.Fatalf("enable: status %d, config %+v", w.Code, got)
	}

	cases := map[string]string{
		"missing ratio":   `{}`,
		"negative ratio":  `{"tail_ratio":-0.1,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}`,
		"ratio above one": `{"tail_ratio":1.1,"tail_delay_min_ms":800,"tail_delay_max_ms":3000}`,
		"missing bounds":  `{"tail_ratio":0.02}`,
		"negative delay":  `{"tail_ratio":0.02,"tail_delay_min_ms":-1,"tail_delay_max_ms":3000}`,
		"reversed bounds": `{"tail_ratio":0.02,"tail_delay_min_ms":3000,"tail_delay_max_ms":800}`,
		"delay overflow":  `{"tail_ratio":0.02,"tail_delay_min_ms":800,"tail_delay_max_ms":9223372036855}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			w := post(body)
			if w.Code != http.StatusUnprocessableEntity {
				t.Errorf("status %d, body %s", w.Code, w.Body)
			}
			if got := chaos.Get(); got != valid {
				t.Errorf("invalid request changed config to %+v", got)
			}
		})
	}

	w = post(`{"tail_ratio":0}`)
	if got := chaos.Get(); w.Code != http.StatusOK || got != (chaos.Config{}) {
		t.Fatalf("disable: status %d, config %+v", w.Code, got)
	}
}

func TestTelemetryContract(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans)))
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithView(sdkmetric.NewView(
		sdkmetric.Instrument{Name: "http.server.request.duration"},
		sdkmetric.Stream{Aggregation: sdkmetric.AggregationExplicitBucketHistogram{Boundaries: telemetry.DurationBuckets}},
	))))

	h := newHandler(nil)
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
