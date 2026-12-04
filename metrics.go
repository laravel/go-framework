package laravel

import (
	"context"
	"time"

	"go.laravel.com/config"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
)

func (a *App) startMetrics(cfg *config.Config) error {
	if cfg.Metrics.Endpoint == "" {
		return nil
	}
	exporter, err := otlpmetrichttp.New(context.Background(), otlpmetrichttp.WithEndpointURL(cfg.Metrics.Endpoint), otlpmetrichttp.WithHeaders(cfg.Metrics.Headers))
	if err != nil {
		return err
	}
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithResource(serviceResource(cfg)), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exporter)))
	a.stopMetrics = provider.Shutdown
	a.kernel.RequestDuration, err = provider.Meter(tracerScope).Float64Histogram("http.server.request.duration", metric.WithUnit("s"), metric.WithDescription("Duration of HTTP server requests."), metric.WithExplicitBucketBoundaries(0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10))
	return err
}
func (a *App) shutDownMetrics() error {
	if a.stopMetrics == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return a.stopMetrics(ctx)
}
