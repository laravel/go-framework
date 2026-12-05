package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// startSpan starts the span of one attempt of a request, as a child of
// ctx's span, so each attempt is a span of its own that sends its own
// traceparent. It returns a nil span when ctx has no span.
func startSpan(ctx context.Context, method string, u *url.URL, attempt int) (context.Context, trace.Span) {
	tracer := telemetry.Child(ctx)
	if tracer == nil {
		return ctx, nil
	}
	_, attrs := telemetry.MethodAttributes(method)
	attrs = append(attrs,
		attribute.String("url.full", spanURL(ctx, u)),
		attribute.String("server.address", u.Hostname()),
	)
	if port, err := strconv.Atoi(u.Port()); err == nil {
		attrs = append(attrs, attribute.Int("server.port", port))
	} else if port := map[string]int{"http": 80, "https": 443}[u.Scheme]; port > 0 {
		attrs = append(attrs, attribute.Int("server.port", port))
	}
	if attempt > 1 {
		attrs = append(attrs, attribute.Int("http.request.resend_count", attempt-1))
	}

	return tracer.Start(ctx, telemetry.SpanMethod(method), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
}

// spanURL returns u for a span's url.full: without user info or a
// fragment, and with each query string value replaced by REDACTED, keeping
// the parameters' names. When ctx came from [telemetry.SecretURL], spanURL
// returns only the scheme and host.
func spanURL(ctx context.Context, u *url.URL) string {
	if telemetry.IsSecretURL(ctx) {
		return originURL(u)
	}
	redacted := *u
	redacted.User, redacted.Fragment, redacted.RawFragment = nil, "", ""
	if redacted.RawQuery != "" {
		params := strings.Split(redacted.RawQuery, "&")
		for i, param := range params {
			if name, _, ok := strings.Cut(param, "="); ok {
				params[i] = name + "=REDACTED"
			}
		}
		redacted.RawQuery = strings.Join(params, "&")
	}

	return redacted.String()
}

// recordOutcome records an attempt's HTTP status on span, and returns what
// fails the span: a 4xx or 5xx response, or the error of an attempt that got
// none.
func recordOutcome(span trace.Span, result sent, err error) error {
	status := 0
	if res := result.response; res != nil {
		status = res.Status
	} else if failed, ok := errors.AsType[*StatusError](err); ok {
		status = failed.Response.Status
	}
	if status > 0 {
		span.SetAttributes(attribute.Int("http.response.status_code", status))
	}
	if status >= 400 {
		return statusFailure(status)
	}

	return err
}

// endSpan ends an attempt's span.
func endSpan(span trace.Span, result sent, err error) {
	if span != nil {
		telemetry.End(span, recordOutcome(span, result, err))
	}
}

func statusFailure(status int) error {
	return telemetry.Failure{Type: strconv.Itoa(status), Description: "HTTP " + strconv.Itoa(status)}
}

// TraceSummary describes the failure by the response's status, never its
// body.
func (e *StatusError) TraceSummary() (string, string) {
	failure := statusFailure(e.Response.Status).(telemetry.Failure)

	return failure.Type, failure.Description
}

// TraceSummary describes the failure by its kind: timeout,
// connection_refused, tls, dns, or _OTHER.
func (e *ConnectionError) TraceSummary() (string, string) {
	kind := "_OTHER"
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	var alert tls.AlertError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case e.timeout || errors.Is(e.Err, context.DeadlineExceeded):
		kind = "timeout"
	case errors.Is(e.Err, syscall.ECONNREFUSED):
		kind = "connection_refused"
	case errors.As(e.Err, &dnsErr):
		kind = "dns"
	case errors.As(e.Err, &certErr), errors.As(e.Err, &recordErr), errors.As(e.Err, &alert),
		errors.As(e.Err, &unknownAuthority), errors.As(e.Err, &hostname), errors.As(e.Err, &invalid):
		kind = "tls"
	}

	return kind, kind
}

// TraceSummary describes the failure without the body that didn't decode.
func (e *DecodeError) TraceSummary() (string, string) {
	return "decode", "HTTP response decode failed"
}
