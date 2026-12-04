package config

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OTLPLogs configures OpenTelemetry log export using the standard OTEL_*
// variables. An empty Endpoint disables export.
type OTLPLogs struct {
	// Endpoint is the OTLP URL. The signal-specific URL takes precedence over
	// the shared URL, to which Laravel appends /v1/logs for HTTP.
	Endpoint string
	// Protocol is http/protobuf (the default) or grpc.
	Protocol string
	// Headers contains the shared headers with any logs-specific overrides.
	Headers map[string]string
	// ServiceName is read from OTEL_SERVICE_NAME. It takes precedence over
	// service.name in ResourceAttributes and App.Name.
	ServiceName string
	// ResourceAttributes describes the service, read from OTEL_RESOURCE_ATTRIBUTES.
	ResourceAttributes map[string]string
	// Compression is none or gzip. An empty value uses the exporter's default.
	Compression string
	// Timeout is the per-export deadline. Zero uses the exporter's default.
	Timeout time.Duration
}

func otlpLogsFromEnv(env *Env) OTLPLogs {
	if env.Bool("OTEL_SDK_DISABLED", false) || !strings.EqualFold(env.String("OTEL_LOGS_EXPORTER", "otlp"), "otlp") {
		return OTLPLogs{}
	}

	endpoint := env.Value("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "", parseEndpoint)
	shared := endpoint == ""
	if shared {
		endpoint = env.Value("OTEL_EXPORTER_OTLP_ENDPOINT", "", parseEndpoint)
	}
	if endpoint == "" {
		return OTLPLogs{}
	}
	protocol := logExportValue(env, "PROTOCOL", "http/protobuf", parseLogProtocol)
	if protocol == "http/protobuf" && shared {
		u, _ := url.Parse(endpoint) // parseEndpoint has already validated it.
		endpoint = u.JoinPath("v1/logs").String()
	}

	headers := map[string]string{}
	for _, name := range []string{"OTEL_EXPORTER_OTLP_HEADERS", "OTEL_EXPORTER_OTLP_LOGS_HEADERS"} {
		for key, value := range env.Value(name, nil, parseKeyValues) {
			headers[strings.ToLower(key)] = value
		}
	}
	if len(headers) == 0 {
		headers = nil
	}

	return OTLPLogs{
		Endpoint:           endpoint,
		Protocol:           protocol,
		Headers:            headers,
		ServiceName:        env.String("OTEL_SERVICE_NAME", ""),
		ResourceAttributes: env.Value("OTEL_RESOURCE_ATTRIBUTES", nil, parseKeyValues),
		Compression:        logExportValue(env, "COMPRESSION", "", parseLogCompression),
		Timeout:            logExportValue(env, "TIMEOUT", 0, parseLogTimeout),
	}
}

func logExportValue[T any](env *Env, key string, fallback T, parse func(string) (T, error)) T {
	if name := "OTEL_EXPORTER_OTLP_LOGS_" + key; env.String(name, "") != "" {
		return env.Value(name, fallback, parse)
	}

	return env.Value("OTEL_EXPORTER_OTLP_"+key, fallback, parse)
}

func parseLogProtocol(value string) (string, error) {
	switch protocol := strings.ToLower(value); protocol {
	case "http/protobuf", "grpc":
		return protocol, nil
	}

	return "", errors.New("isn't http/protobuf or grpc")
}

func parseLogCompression(value string) (string, error) {
	switch compression := strings.ToLower(value); compression {
	case "none", "gzip":
		return compression, nil
	}

	return "", errors.New("isn't none or gzip")
}

func parseLogTimeout(value string) (time.Duration, error) {
	milliseconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || milliseconds <= 0 || milliseconds > (1<<63-1)/int64(time.Millisecond) {
		return 0, errors.New("isn't a positive timeout in milliseconds")
	}

	return time.Duration(milliseconds) * time.Millisecond, nil
}
