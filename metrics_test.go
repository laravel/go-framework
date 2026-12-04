package laravel_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func TestMetricsDeliveredOnCloseWithoutSampledTraces(t *testing.T) {
	received := make(chan *collector.ExportMetricsServiceRequest, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/metrics" || r.Header.Get("x-test") != "value" {
			t.Errorf("unexpected request %s headers %v", r.URL.Path, r.Header)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var req collector.ExportMetricsServiceRequest
		if err := proto.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		received <- &req
	}))
	defer server.Close()
	cfg := laraveltest.Config()
	cfg.Metrics = config.Metrics{Endpoint: server.URL + "/v1/metrics", Headers: map[string]string{"x-test": "value"}}
	cfg.Tracing.Sampler = "always_off"
	app, err := laravel.New(laravel.Options{Config: cfg, TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())), Routes: laravel.Routes{Web: func(route *routing.Router, _ *config.Config) {
		route.Get("/posts/{post}", func(r *web.Request) *web.Response { return web.Text("ok") })
		route.Get("/error", func(r *web.Request) *web.Response { return web.Abort(503) })
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/posts/123", "/posts/456", "/missing", "/error"} {
		app.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-received:
		metrics := req.ResourceMetrics[0].ScopeMetrics[0].Metrics
		if len(metrics) != 1 || metrics[0].Name != "http.server.request.duration" || metrics[0].Unit != "s" {
			t.Fatalf("metrics: %v", metrics)
		}
		histogram := metrics[0].GetHistogram()
		if histogram == nil {
			t.Fatal("missing histogram")
		}
		var count uint64
		foundRoute, foundMissing, foundError := false, false, false
		for _, point := range histogram.DataPoints {
			count += point.Count
			if len(point.ExplicitBounds) != 14 || point.ExplicitBounds[0] != 0.005 {
				t.Errorf("bounds: %v", point.ExplicitBounds)
			}
			attrs := map[string]string{}
			var status int64
			for _, attr := range point.Attributes {
				attrs[attr.Key] = attr.Value.GetStringValue()
				if attr.Key == "http.response.status_code" {
					status = attr.Value.GetIntValue()
				}
			}
			if attrs["http.route"] == "/posts/{post}" && point.Count == 2 {
				foundRoute = true
			}
			if attrs["http.route"] == "" && status == 404 {
				foundMissing = true
			}
			if attrs["error.type"] == "503" && status == 503 {
				foundError = true
			}
		}
		if count != 4 || !foundRoute || !foundMissing || !foundError {
			t.Fatalf("count %d route %v missing %v error %v: %v", count, foundRoute, foundMissing, foundError, histogram)
		}
	default:
		t.Fatal("no metrics delivered during Close")
	}
}
