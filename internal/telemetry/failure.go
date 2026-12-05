package telemetry

import (
	"context"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// End ends span, marked as failed when err isn't nil. It's the only code
// that marks a span as failed: it sets the span's error.type and status
// description from [Summary], so a failure exports what the framework knows
// to be safe, never a query's bound values, a Redis command's arguments, a
// provider's echo of an address, or a response body.
func End(span trace.Span, err error) {
	if err != nil {
		errorType, description := Summary(err)
		span.SetAttributes(attribute.String("error.type", errorType))
		span.SetStatus(codes.Error, description)
	}
	span.End()
}

// A summarizer is a framework error that knows how a span may describe it.
// TraceSummary returns its error.type and status description, or an empty
// error.type when the error only wraps the error that describes the
// failure, such as a command's exit error that wraps the command's.
type summarizer interface {
	TraceSummary() (errorType, description string)
}

// Summary returns the error.type and status description that a span exports
// for err. A framework error anywhere in err's chain describes the failure
// with its summary, even when the app wrapped it. An error with none, which
// came from the app's own code, is _OTHER, described by its message, which
// the app wrote.
func Summary(err error) (errorType, description string) {
	if errorType, description, ok := summarize(err); ok {
		return errorType, description
	}

	return "_OTHER", err.Error()
}

func summarize(err error) (string, string, bool) {
	for err != nil {
		if s, ok := err.(summarizer); ok {
			if errorType, description := s.TraceSummary(); errorType != "" {
				return errorType, description, true
			}
		}
		// go-redis's errors are a Redis server's replies, which repeat the
		// command's arguments, so a span names only the reply's prefix.
		if _, ok := err.(interface{ RedisError() }); ok {
			prefix := redisPrefix(err.Error())
			return prefix, "redis error " + prefix, true
		}
		if isJSON(err) {
			return "json", "JSON error", true
		}
		switch wrapper := err.(type) {
		case interface{ Unwrap() []error }:
			for _, err := range wrapper.Unwrap() {
				if errorType, description, ok := summarize(err); ok {
					return errorType, description, true
				}
			}
			return "", "", false
		case interface{ Unwrap() error }:
			err = wrapper.Unwrap()
		default:
			return "", "", false
		}
	}

	return "", "", false
}

// isJSON reports whether err is an encoding/json error, which can quote
// the input it couldn't handle and the object member names on the path to
// it, such as a map key.
func isJSON(err error) bool {
	switch err.(type) {
	case *json.SemanticError, *jsontext.SyntacticError, *jsonv1.SyntaxError, *jsonv1.UnmarshalTypeError,
		*jsonv1.InvalidUnmarshalError, *jsonv1.UnsupportedTypeError, *jsonv1.UnsupportedValueError, *jsonv1.MarshalerError:
		return true
	}

	return false
}

// redisPrefix returns the error code that starts a Redis error reply, such
// as WRONGTYPE, or _OTHER for a reply without one.
func redisPrefix(reply string) string {
	prefix, _, _ := strings.Cut(reply, " ")
	if prefix == "" || strings.TrimFunc(prefix, func(r rune) bool { return r >= 'A' && r <= 'Z' }) != "" {
		return "_OTHER"
	}

	return prefix
}

// A Failure is a failure without an error of its own, such as a 5xx
// response or an exit status, with the error.type and description its span
// exports.
type Failure struct {
	Type, Description string
}

func (f Failure) Error() string { return f.Description }

// TraceSummary returns the failure's error.type and description.
func (f Failure) TraceSummary() (string, string) { return f.Type, f.Description }

type loggedErrorKey struct{}

// LoggingError returns a copy of ctx for a framework log line whose message
// holds err's message, so its span event holds err's [Summary] instead,
// while the line itself keeps the whole message.
func LoggingError(ctx context.Context, err error) context.Context {
	return context.WithValue(ctx, loggedErrorKey{}, err)
}

type localOnlyKey struct{}

// LocalOnly returns a copy of ctx for framework log lines that show content,
// such as the log mail transport's preview of an email, which reach the
// application's logs but aren't span events.
func LocalOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, localOnlyKey{}, true)
}

type secretURLKey struct{}

// SecretURL returns a copy of ctx for outgoing HTTP requests whose URL path
// carries a secret, such as a Slack incoming webhook or interaction response
// URL, so spans, debug logs, and connection errors keep only the scheme and
// host.
func SecretURL(ctx context.Context) context.Context {
	return context.WithValue(ctx, secretURLKey{}, true)
}

// IsSecretURL reports whether ctx came from [SecretURL].
func IsSecretURL(ctx context.Context) bool {
	secret, _ := ctx.Value(secretURLKey{}).(bool)

	return secret
}
