package laravel

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"go.laravel.com/config"
	"go.laravel.com/internal/loghandler"
	"go.laravel.com/internal/terminal"
)

// newOTLPLogHandler builds an app-owned log provider without changing the
// global OpenTelemetry provider. The bridge takes trace and span IDs directly
// from the logging context.
func newOTLPLogHandler(cfg *config.Config) (slog.Handler, func(context.Context) error, error) {
	otlp := cfg.Log.OTLP
	exporter, err := newLogExporter(otlp)
	if err != nil {
		return nil, nil, fmt.Errorf("log: start OTLP exporter: %w", err)
	}
	provider := sdklog.NewLoggerProvider(
		sdklog.WithResource(serviceResource(cfg.App.Name, otlp.ServiceName, otlp.ResourceAttributes)),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(&otlpLogExporter{Exporter: exporter})),
	)
	handler := loghandler.New(otelslog.NewHandler(tracerScope, otelslog.WithLoggerProvider(provider)), loghandler.Options{
		GroupContext: true,
	})

	return packageLevels{Handler: handler, base: cfg.Log.Level, overrides: cfg.Log.Levels}, provider.Shutdown, nil
}

func newLogExporter(cfg config.OTLPLogs) (sdklog.Exporter, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil || endpoint.Hostname() == "" || endpoint.Scheme != "http" && endpoint.Scheme != "https" {
		return nil, fmt.Errorf("the endpoint must be an http or https URL")
	}

	ctx := context.Background()
	switch cfg.Protocol {
	case "grpc":
		opts := []otlploggrpc.Option{
			otlploggrpc.WithEndpointURL(cfg.Endpoint),
			otlploggrpc.WithHeaders(cfg.Headers),
		}
		if cfg.Compression != "" {
			opts = append(opts, otlploggrpc.WithCompressor(cfg.Compression))
		}
		if cfg.Timeout > 0 {
			opts = append(opts, otlploggrpc.WithTimeout(cfg.Timeout))
		}

		return otlploggrpc.New(ctx, opts...)
	case "", "http/protobuf":
		if endpoint.Path == "" {
			endpoint.Path = "/"
		}
		opts := []otlploghttp.Option{
			otlploghttp.WithEndpointURL(endpoint.String()),
			otlploghttp.WithHeaders(cfg.Headers),
		}
		switch cfg.Compression {
		case "gzip":
			opts = append(opts, otlploghttp.WithCompression(otlploghttp.GzipCompression))
		case "none":
			opts = append(opts, otlploghttp.WithCompression(otlploghttp.NoCompression))
		}
		if cfg.Timeout > 0 {
			opts = append(opts, otlploghttp.WithTimeout(cfg.Timeout))
		}

		return otlploghttp.New(ctx, opts...)
	default:
		return nil, fmt.Errorf("unsupported OTLP protocol %q", cfg.Protocol)
	}
}

// otlpLogExporter reports failed batches directly to stderr. Returning an
// export error would send it to the SDK's global error handler, which an
// application may have configured to write to slog and re-enter this exporter.
type otlpLogExporter struct {
	sdklog.Exporter
	failing bool
}

func (e *otlpLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	if len(records) == 0 {
		return nil
	}
	err := e.Exporter.Export(ctx, records)
	if err != nil && !e.failing {
		fmt.Fprintf(terminal.Stderr, "log: OTLP logs couldn't be exported: %v\n", err)
	}
	e.failing = err != nil

	return nil
}

func shutDownOTLPLogs(shutdown func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	return shutdown(ctx)
}
