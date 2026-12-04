package web

import (
	"net/http"
	"strconv"
	"time"

	"go.laravel.com/internal/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

func (k *Kernel) recordRequestDuration(r *Request, duration time.Duration, responseStatus, status int, disconnected bool) {
	if k.RequestDuration == nil {
		return
	}
	method, _ := telemetry.MethodAttributes(r.Method)
	if r.Method == "QUERY" {
		method = "QUERY"
	}
	attrs := []attribute.KeyValue{attribute.String("http.request.method", method), attribute.String("url.scheme", scheme(r.state.secure))}
	if route := r.state.route.URI; route != "" {
		attrs = append(attrs, attribute.String("http.route", route))
	}
	if responseStatus != 0 {
		attrs = append(attrs, attribute.Int("http.response.status_code", responseStatus))
	}
	if status >= http.StatusInternalServerError {
		attrs = append(attrs, attribute.String("error.type", strconv.Itoa(status)))
	} else if disconnected {
		attrs = append(attrs, attribute.String("error.type", "client_closed"))
	}
	k.RequestDuration.Record(r.Context(), duration.Seconds(), metric.WithAttributes(attrs...))
}
