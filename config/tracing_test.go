package config_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"go.laravel.com/config"
)

func TestTracingReadsOpenTelemetrysVariables(t *testing.T) {
	env := config.NewEnv(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT":            "http://localhost:4318/",
		"OTEL_EXPORTER_OTLP_HEADERS":             "x-api-key=shared,x-team=storefront",
		"OTEL_EXPORTER_OTLP_TRACES_HEADERS":      "x-sentry-auth=sentry%20sentry_key%3Dabc, x-api-key=traces",
		"OTEL_SERVICE_NAME":                      "storefront",
		"OTEL_RESOURCE_ATTRIBUTES":               "deployment.environment.name=production",
		"OTEL_TRACES_SAMPLER":                    "ParentBased_TraceIDRatio",
		"OTEL_TRACES_SAMPLER_ARG":                "0.1",
		"OTEL_TRACES_SENSITIVE_QUERY_PARAMETERS": "token, sig",
	})

	want := config.Tracing{
		Endpoint:                 "http://localhost:4318/v1/traces",
		Headers:                  map[string]string{"x-api-key": "traces", "x-team": "storefront", "x-sentry-auth": "sentry sentry_key=abc"},
		ServiceName:              "storefront",
		ResourceAttributes:       map[string]string{"deployment.environment.name": "production"},
		Sampler:                  "parentbased_traceidratio",
		SamplerRatio:             0.1,
		SensitiveQueryParameters: []string{"token", "sig"},
	}
	if diff := cmp.Diff(want, config.FromEnv(env).Tracing); diff != "" {
		t.Errorf("FromEnv().Tracing mismatch (-want +got):\n%s", diff)
	}
	if err := env.Err(); err != nil {
		t.Errorf("Err() = %v, want nil", err)
	}
}

func TestTracesAreExportedToTheConfiguredEndpointUnlessTheyAreDisabled(t *testing.T) {
	base := "http://localhost:4318"
	traces := "https://o1.ingest.us.sentry.io/api/2/integration/otlp/v1/traces"
	tests := []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{}, ""},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": base}, base + "/v1/traces"},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": base, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": traces}, traces},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": base, "OTEL_SDK_DISABLED": "true"}, ""},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": base, "OTEL_TRACES_EXPORTER": "none"}, ""},
		{map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": base, "OTEL_TRACES_EXPORTER": "otlp"}, base + "/v1/traces"},
	}
	for _, test := range tests {
		if got := config.FromEnv(config.NewEnv(test.vars)).Tracing.Endpoint; got != test.want {
			t.Errorf("with %v, Endpoint = %q, want %q", test.vars, got, test.want)
		}
	}
}

func TestInvalidTracingSettingsAreReported(t *testing.T) {
	env := config.NewEnv(map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "localhost:4318",
		"OTEL_EXPORTER_OTLP_HEADERS":  "x-api-key",
		"OTEL_TRACES_SAMPLER":         "sometimes",
		"OTEL_TRACES_SAMPLER_ARG":     "10",
	})

	tracing := config.FromEnv(env).Tracing
	if tracing.Endpoint != "" || tracing.Sampler != "parentbased_always_on" || tracing.SamplerRatio != 1 {
		t.Errorf("Tracing = %+v, want the defaults", tracing)
	}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS", "OTEL_TRACES_SAMPLER", "OTEL_TRACES_SAMPLER_ARG"} {
		if err := env.Err(); err == nil || !strings.Contains(err.Error(), name+" is set to") {
			t.Errorf("Err() = %v, want it to report %s", err, name)
		}
	}
}
