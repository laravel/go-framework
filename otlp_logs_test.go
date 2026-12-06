package laravel

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"

	"go.laravel.com/config"
	"go.laravel.com/internal/terminal"
	"go.laravel.com/log"
)

func TestOTLPLogsFlushAtClose(t *testing.T) {
	t.Setenv("OTEL_BLRP_SCHEDULE_DELAY", "60000")

	var mu sync.Mutex
	var exports []*collector.ExportLogsServiceRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/collector/v1/logs" {
			t.Errorf("OTLP request = %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Shared") != "one" || r.Header.Get("X-Token") != "logs two" {
			t.Error("OTLP request did not receive merged headers")
		}
		if r.Header.Get("Content-Encoding") != "gzip" {
			t.Error("OTLP request did not use gzip")
		}
		reader, err := gzip.NewReader(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer reader.Close()
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		request := new(collector.ExportLogsServiceRequest)
		if err := proto.Unmarshal(body, request); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		exports = append(exports, request)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	defer server.Close()

	cfg := config.FromEnv(config.NewEnv(map[string]string{
		"APP_NAME":                            "shop",
		"OTEL_EXPORTER_OTLP_ENDPOINT":         server.URL + "/collector/",
		"OTEL_TRACES_EXPORTER":                "none",
		"OTEL_EXPORTER_OTLP_HEADERS":          "X-Shared=one,X-Token=common",
		"OTEL_EXPORTER_OTLP_LOGS_HEADERS":     "x-token=logs%20two",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION": "gzip",
		"OTEL_SERVICE_NAME":                   "checkout",
		"OTEL_RESOURCE_ATTRIBUTES":            "service.name=fallback,deployment.environment.name=test",
		"LOG_CHANNEL":                         "daily",
		"LOG_DAILY_FORMAT":                    "json",
		"LOG_DAILY_LEVEL":                     "error",
		"LOG_LEVEL":                           "info,go.laravel.com=debug",
	}))
	cfg.App.BasePath = t.TempDir()
	app, err := New(Options{Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	traceID := trace.TraceID{1, 2, 3}
	spanID := trace.SpanID{4, 5, 6}
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled,
	}))
	ctx = log.With(ctx, "tenant", "acme")
	logger := app.kernel.Logger.With("order", 42).WithGroup("payment")
	logger.DebugContext(ctx, "checkout debug", "method", "card")
	// A synthetic record with no PC uses the base level, with no package override.
	if err := logger.Handler().Handle(ctx, slog.NewRecord(time.Now(), slog.LevelDebug, "below base", 0)); err != nil {
		t.Fatal(err)
	}
	if err := logger.Handler().Handle(ctx, slog.NewRecord(time.Now(), slog.LevelInfo, "above base", 0)); err != nil {
		t.Fatal(err)
	}
	logger.ErrorContext(ctx, "checkout error")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	logger.ErrorContext(ctx, "after close")

	mu.Lock()
	defer mu.Unlock()
	var records []*logspb.LogRecord
	for _, request := range exports {
		for _, resource := range request.ResourceLogs {
			attrs := map[string]string{}
			for _, attr := range resource.Resource.Attributes {
				attrs[attr.Key] = attr.Value.GetStringValue()
			}
			if attrs["service.name"] != "checkout" || attrs["deployment.environment.name"] != "test" {
				t.Errorf("resource = %v", attrs)
			}
			for _, scope := range resource.ScopeLogs {
				records = append(records, scope.LogRecords...)
			}
		}
	}
	var messages []string
	for _, record := range records {
		messages = append(messages, record.Body.GetStringValue())
	}
	if !slices.Equal(messages, []string{"checkout debug", "above base", "checkout error"}) {
		t.Fatalf("OTLP messages = %q, want checkout debug, above base, and checkout error", messages)
	}
	debug := records[0]
	if debug.SeverityNumber != logspb.SeverityNumber_SEVERITY_NUMBER_DEBUG ||
		!bytes.Equal(debug.TraceId, traceID[:]) || !bytes.Equal(debug.SpanId, spanID[:]) {
		t.Errorf("OTLP severity or span context missing: %v", debug)
	}
	attrs := map[string]string{}
	for _, attr := range debug.Attributes {
		attrs[attr.Key] = attr.Value.String()
	}
	if !strings.Contains(attrs["context"], "acme") || !strings.Contains(attrs["order"], "42") ||
		!strings.Contains(attrs["payment"], "card") {
		t.Errorf("OTLP structured attributes = %v", attrs)
	}

	files, err := filepath.Glob(cfg.App.StoragePath("logs/laravel-*.log"))
	if err != nil || len(files) != 1 {
		t.Fatalf("daily files = %v, %v", files, err)
	}
	daily, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(daily, []byte("below base")) || bytes.Contains(daily, []byte("above base")) ||
		!bytes.Contains(daily, []byte("checkout debug")) || !bytes.Contains(daily, []byte("checkout error")) ||
		!bytes.Contains(daily, []byte(traceID.String())) {
		t.Errorf("daily log = %s", daily)
	}
}

func TestOTLPLogsOverGRPC(t *testing.T) {
	t.Setenv("OTEL_BLRP_SCHEDULE_DELAY", "60000")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan *collector.ExportLogsServiceRequest, 1)
	server := grpc.NewServer()
	collector.RegisterLogsServiceServer(server, grpcLogReceiver{t: t, received: received})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)

	cfg := config.FromEnv(config.NewEnv(map[string]string{
		"APP_NAME":                         "shop",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://" + listener.Addr().String(),
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL": "grpc",
		"OTEL_EXPORTER_OTLP_LOGS_HEADERS":  "x-token=grpc",
	}))
	var local bytes.Buffer
	app, err := New(Options{
		Config: cfg,
		Logger: slog.New(slog.NewTextHandler(&local, &slog.HandlerOptions{Level: slog.LevelWarn})),
	})
	if err != nil {
		t.Fatal(err)
	}
	app.kernel.Logger.Info("placed an order")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if local.Len() != 0 {
		t.Errorf("custom logger wrote a record below its level: %s", &local)
	}

	select {
	case request := <-received:
		resource := request.GetResourceLogs()[0]
		if got := resource.GetScopeLogs()[0].GetLogRecords()[0].GetBody().GetStringValue(); got != "placed an order" {
			t.Errorf("gRPC message = %q", got)
		}
		for _, attr := range resource.GetResource().GetAttributes() {
			if attr.Key == "service.name" && attr.Value.GetStringValue() == "shop" {
				return
			}
		}
		t.Error("gRPC resource did not get its service name from APP_NAME")
	default:
		t.Fatal("gRPC receiver got no export before Close returned")
	}
}

type grpcLogReceiver struct {
	collector.UnimplementedLogsServiceServer
	t        *testing.T
	received chan<- *collector.ExportLogsServiceRequest
}

func (s grpcLogReceiver) Export(ctx context.Context, req *collector.ExportLogsServiceRequest) (*collector.ExportLogsServiceResponse, error) {
	if got := metadata.ValueFromIncomingContext(ctx, "x-token"); !slices.Equal(got, []string{"grpc"}) {
		s.t.Errorf("gRPC header = %v", got)
	}
	select {
	case s.received <- req:
	default:
		s.t.Error("gRPC receiver got more than one request")
	}

	return new(collector.ExportLogsServiceResponse), nil
}

func TestOTLPLogsFailureLeavesLocalOutputAvailable(t *testing.T) {
	t.Setenv("OTEL_BLRP_SCHEDULE_DELAY", "60000")

	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	var diagnostics, local bytes.Buffer
	previous := terminal.Stderr
	t.Cleanup(func() { terminal.Stderr = previous })
	terminal.Stderr = &diagnostics
	cfg := config.FromEnv(config.NewEnv(map[string]string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": server.URL + "/logs",
	}))
	app, err := New(Options{Config: cfg, Logger: slog.New(slog.NewTextHandler(&local, nil))})
	if err != nil {
		t.Fatal(err)
	}
	app.kernel.Logger.Info("locally visible")
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}
	if count := requests.Load(); count != 1 {
		t.Errorf("failed export made %d requests, want 1", count)
	}
	if !strings.Contains(diagnostics.String(), "OTLP logs couldn't be exported") {
		t.Errorf("export failure diagnostic = %q", &diagnostics)
	}
	if !strings.Contains(local.String(), "locally visible") || strings.Contains(local.String(), "couldn't be exported") {
		t.Errorf("local output = %q", &local)
	}
}
