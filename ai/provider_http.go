package ai

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// errTimedOut is the cause of a request's context when the request's own
// timeout passes, rather than the caller's context ending.
var errTimedOut = fmt.Errorf("%w: %w", ErrCancelled, context.DeadlineExceeded)

// sendError describes a request that got no response. Another provider may be
// tried unless the caller's context ended.
func sendError(ctx context.Context, provider string, err error) error {
	if ctx.Err() != nil && context.Cause(ctx) != errTimedOut {
		return fmt.Errorf("%w: %v", ErrCancelled, ctx.Err())
	}

	return &ProviderError{
		Provider:  provider,
		Message:   err.Error(),
		Retryable: true,
		Err:       err,
	}
}

// Prompt caches compare prefixes, including JSON embedded in tool results and replayed messages.
func marshalProviderJSON(v any) ([]byte, error) {
	return json.Marshal(v, json.Deterministic(true))
}

func doJSONRequest(
	ctx context.Context,
	client *http.Client,
	provider string,
	endpoint string,
	headers map[string]string,
	body any,
	timeout time.Duration,
) ([]byte, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, timeout, errTimedOut)
		defer cancel()
	}

	payload, err := marshalProviderJSON(body)
	if err != nil {
		return nil, fmt.Errorf("ai: marshaling request for %s: %w", provider, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("ai: creating request for %s: %w", provider, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	raw, _, err := sendRequest(client, req, provider, headers, 32<<20)
	return raw, err
}

func doRawRequest(
	ctx context.Context,
	client *http.Client,
	provider string,
	endpoint string,
	contentType string,
	headers map[string]string,
	body []byte,
	timeout time.Duration,
) ([]byte, http.Header, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, timeout, errTimedOut)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, nil, fmt.Errorf("ai: creating request for %s: %w", provider, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	return sendRequest(client, req, provider, headers, 64<<20)
}

func sendRequest(client *http.Client, req *http.Request, provider string, headers map[string]string, limit int64) ([]byte, http.Header, error) {
	res, err := client.Do(req)
	if err != nil {
		return nil, nil, sendError(req.Context(), provider, err)
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, limit))
	if err != nil {
		return nil, nil, &ProviderError{
			Provider:  provider,
			Status:    res.StatusCode,
			Message:   err.Error(),
			Retryable: true,
			Err:       err,
		}
	}

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, nil, classifyHTTPError(provider, headers, res.StatusCode, res.Header, raw)
	}

	return raw, res.Header, nil
}

func mergeHeaders(headers ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, h := range headers {
		maps.Copy(out, h)
	}
	return out
}

func openSSERequest(
	ctx context.Context,
	client *http.Client,
	provider string,
	endpoint string,
	headers map[string]string,
	body any,
	timeout time.Duration,
) (*http.Response, context.CancelFunc, error) {
	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeoutCause(ctx, timeout, errTimedOut)
	}

	payload, err := marshalProviderJSON(body)
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("ai: marshaling stream request for %s: %w", provider, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		cancel()
		return nil, nil, fmt.Errorf("ai: creating stream request for %s: %w", provider, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	res, err := client.Do(req)
	if err != nil {
		defer cancel()
		return nil, nil, sendError(ctx, provider, err)
	}

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		defer res.Body.Close()
		defer cancel()
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
		return nil, nil, classifyHTTPError(provider, headers, res.StatusCode, res.Header, raw)
	}

	return res, cancel, nil
}

// classifyHTTPError turns a failed response into a typed error. sent holds the
// request's headers, whose API key some endpoints quote in the message.
func classifyHTTPError(provider string, sent map[string]string, status int, headers http.Header, body []byte) error {
	code, msg := extractProviderErrorMessage(body, sent)
	if msg == "" {
		msg = http.StatusText(status)
	}
	lowerCode := strings.ToLower(code)
	lowerMsg := strings.ToLower(msg)

	if status == http.StatusPaymentRequired ||
		strings.Contains(lowerCode, "insufficient_quota") ||
		strings.Contains(lowerMsg, "credit balance is too low") ||
		strings.Contains(lowerMsg, "insufficient credits") ||
		strings.Contains(lowerMsg, "insufficient quota") {
		return &InsufficientCreditsError{Provider: provider, Message: msg}
	}

	if status == 529 || strings.Contains(lowerCode, "overloaded") || strings.Contains(lowerMsg, "overloaded") {
		return &OverloadedError{Provider: provider, Status: status, Message: msg}
	}

	if status == http.StatusTooManyRequests || strings.Contains(lowerCode, "rate_limit") {
		retryAfter := parseRetryAfter(headers.Get("Retry-After"))
		return &RateLimitedError{
			Provider:   provider,
			RetryAfter: retryAfter,
			Message:    msg,
		}
	}

	retryable := status == http.StatusRequestTimeout || status >= 500
	return &ProviderError{
		Provider:  provider,
		Status:    status,
		Code:      code,
		Message:   msg,
		Retryable: retryable,
	}
}

// redactAPIKey replaces the API key in the sent headers wherever msg quotes it.
func redactAPIKey(msg string, sent map[string]string) string {
	for name, value := range sent {
		switch strings.ToLower(name) {
		case "authorization", "x-api-key", "x-goog-api-key", "xi-api-key":
			if key := strings.TrimPrefix(value, "Bearer "); key != "" {
				msg = strings.ReplaceAll(msg, key, "[redacted]")
			}
		}
	}
	return msg
}

func extractProviderErrorMessage(body []byte, sent map[string]string) (code, msg string) {
	if len(body) == 0 {
		return "", ""
	}
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		s := redactAPIKey(strings.TrimSpace(string(body)), sent)
		if len(s) > 400 {
			s = s[:400]
		}
		return "", s
	}
	if errObj, ok := parsed["error"].(map[string]any); ok {
		code = stringField(errObj, "code")
		if code == "" {
			code = stringField(errObj, "type")
		}
		if code == "" {
			code = stringField(errObj, "status")
		}
		msg = stringField(errObj, "message")
		if msg != "" {
			return code, redactAPIKey(msg, sent)
		}
	}
	if m := stringField(parsed, "message"); m != "" {
		return stringField(parsed, "code"), redactAPIKey(m, sent)
	}
	return "", redactAPIKey(strings.TrimSpace(string(body)), sent)
}

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(val); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func floatField(m map[string]any, key string) float64 {
	v, _ := m[key].(float64)
	return v
}

func uint64Field(m map[string]any, key string) uint64 {
	switch v := m[key].(type) {
	case float64:
		if v > 0 {
			return uint64(v)
		}
	case int:
		if v > 0 {
			return uint64(v)
		}
	case int64:
		if v > 0 {
			return uint64(v)
		}
	}
	return 0
}

func firstUint64Field(m map[string]any, keys ...string) uint64 {
	for _, k := range keys {
		if v := uint64Field(m, k); v > 0 {
			return v
		}
	}
	return 0
}

func mapField(m map[string]any, key string) map[string]any {
	sub, _ := m[key].(map[string]any)
	return sub
}

func sliceField(m map[string]any, key string) []any {
	sub, _ := m[key].([]any)
	return sub
}

func rawUsage(usage map[string]any) jsontext.Value {
	if len(usage) == 0 {
		return nil
	}
	return mustMarshalRaw(usage)
}
