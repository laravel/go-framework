package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/config"
)

func TestOTLPLogsConfiguration(t *testing.T) {
	const base = "https://collector.example/otlp/"
	for _, test := range []struct {
		name string
		vars map[string]string
		want config.OTLPLogs
	}{
		{"no endpoint", nil, config.OTLPLogs{}},
		{"shared HTTP endpoint", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": base,
		}, config.OTLPLogs{Endpoint: base + "v1/logs", Protocol: "http/protobuf"}},
		{"specific HTTP endpoint", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT":         base,
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":    "https://collector.example/custom",
			"OTEL_EXPORTER_OTLP_PROTOCOL":         "grpc",
			"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL":    "http/protobuf",
			"OTEL_EXPORTER_OTLP_COMPRESSION":      "gzip",
			"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION": "none",
			"OTEL_EXPORTER_OTLP_TIMEOUT":          "900",
			"OTEL_EXPORTER_OTLP_LOGS_TIMEOUT":     "1500",
		}, config.OTLPLogs{Endpoint: "https://collector.example/custom", Protocol: "http/protobuf", Compression: "none", Timeout: 1500 * time.Millisecond}},
		{"specific HTTP endpoint without path", map[string]string{
			"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "https://collector.example",
		}, config.OTLPLogs{Endpoint: "https://collector.example", Protocol: "http/protobuf"}},
		{"shared gRPC endpoint", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector.example:4317",
			"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
		}, config.OTLPLogs{Endpoint: "http://collector.example:4317", Protocol: "grpc"}},
		{"logs disabled", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": base,
			"OTEL_LOGS_EXPORTER":          "none",
		}, config.OTLPLogs{}},
		{"another exporter selected", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": base,
			"OTEL_LOGS_EXPORTER":          "console",
		}, config.OTLPLogs{}},
		{"SDK disabled", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": base,
			"OTEL_SDK_DISABLED":           "true",
		}, config.OTLPLogs{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := config.NewEnv(test.vars)
			got := config.FromEnv(env).Log.OTLP
			if err := env.Err(); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(test.want, got); diff != "" {
				t.Errorf("Log.OTLP mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInvalidOTLPLogsConfigurationIsReported(t *testing.T) {
	env := config.NewEnv(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":         "https://collector.example",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT":    "bad endpoint",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL":    "bogus",
		"OTEL_EXPORTER_OTLP_LOGS_HEADERS":     "missing-value",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION": "brotli",
		"OTEL_EXPORTER_OTLP_LOGS_TIMEOUT":     "9000000000000000000",
	})
	_ = config.FromEnv(env)
	err := env.Err()
	if err == nil {
		t.Fatal("expected configuration errors")
	}
	for _, setting := range []string{"ENDPOINT", "PROTOCOL", "HEADERS", "COMPRESSION", "TIMEOUT"} {
		if !strings.Contains(err.Error(), "OTEL_EXPORTER_OTLP_LOGS_"+setting) {
			t.Errorf("configuration error does not mention %s: %v", setting, err)
		}
	}
}
