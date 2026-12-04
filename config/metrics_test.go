package config_test

import (
	"go.laravel.com/config"
	"testing"
)

func TestMetricsEnvironment(t *testing.T) {
	for _, tt := range []struct {
		vars     map[string]string
		endpoint string
	}{
		{map[string]string{}, ""},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318/"}, "http://localhost:4318/v1/metrics"},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT": "http://localhost:4319/custom"}, "http://localhost:4319/custom"},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318", "OTEL_METRICS_EXPORTER": "none"}, ""},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318", "OTEL_SDK_DISABLED": "true"}, ""},
	} {
		env := config.NewEnv(tt.vars)
		if got := config.FromEnv(env).Metrics.Endpoint; got != tt.endpoint {
			t.Errorf("%v: got %q want %q", tt.vars, got, tt.endpoint)
		}
		if err := env.Err(); err != nil {
			t.Fatal(err)
		}
	}
	env := config.NewEnv(map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "a=one,b=two", "OTEL_EXPORTER_OTLP_METRICS_HEADERS": "a=three"})
	h := config.FromEnv(env).Metrics.Headers
	if h["a"] != "three" || h["b"] != "two" {
		t.Fatalf("headers: %v", h)
	}
}
