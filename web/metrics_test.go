package web_test

import (
	"context"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"go.laravel.com/web"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRequestMetricWaitsForStreamAndBoundsMethod(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer provider.Shutdown(context.Background())
	histogram, err := provider.Meter("test").Float64Histogram("http.server.request.duration", metric.WithUnit("s"))
	if err != nil {
		t.Fatal(err)
	}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	kernel := &web.Kernel{RequestDuration: histogram, Handler: func(r *web.Request) *web.Response {
		r.SetRoute(web.Route{URI: "/stream/{id}"})
		return web.Stream(func(w io.Writer) error { close(started); <-release; _, err := io.WriteString(w, "ok"); return err })
	}}
	go func() {
		defer close(done)
		kernel.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("CUSTOM", "/stream/123?secret=x", nil))
	}()
	<-started
	var before metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &before); err != nil {
		t.Fatal(err)
	}
	if len(before.ScopeMetrics) > 0 && len(before.ScopeMetrics[0].Metrics) > 0 {
		t.Fatal("recorded before stream completed")
	}
	time.Sleep(10 * time.Millisecond)
	close(release)
	<-done
	var result metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &result); err != nil {
		t.Fatal(err)
	}
	data := result.ScopeMetrics[0].Metrics[0].Data.(metricdata.Histogram[float64]).DataPoints[0]
	if data.Count != 1 || data.Sum < 0.01 {
		t.Fatalf("stream duration: %+v", data)
	}
	attrs := data.Attributes.ToSlice()
	seenMethod, seenRoute := false, false
	for _, attr := range attrs {
		switch string(attr.Key) {
		case "http.request.method":
			seenMethod = attr.Value.AsString() == "_OTHER"
		case "http.route":
			seenRoute = attr.Value.AsString() == "/stream/{id}"
		case "http.request.method_original", "url.path":
			t.Errorf("unbounded attribute %v", attr)
		}
	}
	if !seenMethod || !seenRoute {
		t.Fatalf("attributes: %v", attrs)
	}
}
