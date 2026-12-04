package config

import "strings"

// Metrics holds the OTLP HTTP metrics exporter settings.
type Metrics struct {
	// Endpoint is the complete metrics URL. Empty disables metrics export.
	Endpoint string
	// Headers are merged from the common and metrics-specific OTLP headers.
	Headers map[string]string
}

func metricsFromEnv(env *Env) Metrics {
	headers := env.Value("OTEL_EXPORTER_OTLP_HEADERS", nil, parseKeyValues)
	for key, value := range env.Value("OTEL_EXPORTER_OTLP_METRICS_HEADERS", nil, parseKeyValues) {
		if headers == nil {
			headers = map[string]string{}
		}
		headers[key] = value
	}
	var endpoint string
	if !env.Bool("OTEL_SDK_DISABLED", false) && !strings.EqualFold(env.String("OTEL_METRICS_EXPORTER", "otlp"), "none") {
		endpoint = env.Value("OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "", parseEndpoint)
		if endpoint == "" {
			if base := env.Value("OTEL_EXPORTER_OTLP_ENDPOINT", "", parseEndpoint); base != "" {
				endpoint = strings.TrimRight(base, "/") + "/v1/metrics"
			}
		}
	}
	return Metrics{Endpoint: endpoint, Headers: headers}
}
