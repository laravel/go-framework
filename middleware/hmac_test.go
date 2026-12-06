package middleware_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.laravel.com/cache"
	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/middleware"
	"go.laravel.com/routing"
	"go.laravel.com/web"
	"go.laravel.com/webtest"
)

type webhookTestScope struct {
	cfg    *config.Config
	logger *slog.Logger
	clock  *scope.Clock
	cache  *cache.Cache
	stores map[string]*cache.Cache
}

func (s webhookTestScope) Config() *config.Config { return s.cfg }
func (s webhookTestScope) Logger() *slog.Logger   { return s.logger }
func (s webhookTestScope) Clock() *scope.Clock    { return s.clock }
func (s webhookTestScope) Cache() *cache.Cache    { return s.cache }
func (s webhookTestScope) NamedCache(name string) (*cache.Cache, error) {
	if c, ok := s.stores[name]; ok {
		return c, nil
	}

	return nil, context.DeadlineExceeded
}

func serveWebhook(t *testing.T, register func(route *routing.Router), stores ...map[string]*cache.Cache) (*webtest.Client, *scope.Clock) {
	t.Helper()

	cfg := settings()
	logger := slog.New(slog.DiscardHandler)
	clock := &scope.Clock{}
	defaultCache := cache.New(cache.NewMemoryStore(), "")

	var named map[string]*cache.Cache
	if len(stores) > 0 {
		named = stores[0]
	}

	router := routing.New()
	register(router)
	handler, err := router.Handler()
	if err != nil {
		t.Fatal(err)
	}

	kernel := &web.Kernel{
		Config:  cfg,
		Handler: handler,
		Logger:  logger,
		Scope: func(r *web.Request) context.Context {
			return scope.With(r.Context(), webhookTestScope{
				cfg:    cfg,
				logger: logger,
				clock:  clock,
				cache:  defaultCache,
				stores: named,
			})
		},
	}

	return webtest.New(t, kernel), clock
}

func signHex(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)

	return hex.EncodeToString(mac.Sum(nil))
}

func signBase64(secret string, payload []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)

	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func postRaw(client *webtest.Client, path, body string, headers map[string]string) *webtest.Response {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	return client.Do(req)
}

func TestVerifyHMACAcceptsValidSignatureAndPreservesBody(t *testing.T) {
	const secret = "top-secret"
	body := `{"event":"push","repo":"go-framework"}`

	client, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Header: "X-Hub-Signature-256",
			Prefix: "sha256=",
			Secret: secret,
		}).Post("/hook", func(r *web.Request) *web.Response {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				return web.Fail(err)
			}

			return web.Text(string(raw))
		})
	})

	postRaw(client, "/hook", body, map[string]string{
		"X-Hub-Signature-256": "sha256=" + signHex(secret, []byte(body)),
	}).AssertOK().AssertSee(body)
}

func TestVerifyHMACRejectsInvalidMissingAndTamperedSignatures(t *testing.T) {
	const secret = "top-secret"
	body := `{"event":"push"}`

	client, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Header: "X-Hub-Signature-256",
			Prefix: "sha256=",
			Secret: secret,
		}).Post("/hook", text("ok"))
	})

	postRaw(client, "/hook", body, nil).AssertForbidden()
	postRaw(client, "/hook", body, map[string]string{
		"X-Hub-Signature-256": signHex(secret, []byte(body)),
	}).AssertForbidden()
	postRaw(client, "/hook", body, map[string]string{
		"X-Hub-Signature-256": "sha256=not-hex",
	}).AssertForbidden()
	postRaw(client, "/hook", body, map[string]string{
		"X-Hub-Signature-256": "sha256=" + signHex("wrong", []byte(body)),
	}).AssertForbidden()
	postRaw(client, "/hook", `{"event":"tampered"}`, map[string]string{
		"X-Hub-Signature-256": "sha256=" + signHex(secret, []byte(body)),
	}).AssertForbidden()
}

func TestVerifyHMACRequiresNonEmptySecret(t *testing.T) {
	body := `{"event":"push"}`
	client, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Header: "X-Signature-256",
		}).Post("/hook", text("ok"))
	})

	postRaw(client, "/hook", body, map[string]string{
		"X-Signature-256": signHex("", []byte(body)),
	}).AssertStatus(http.StatusInternalServerError)
}

func TestVerifyHMACSupportsBase64AndSecretRotation(t *testing.T) {
	body := `{"event":"invoice.paid"}`
	client, _ := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Header:   "X-Webhook-Sig",
			Encoding: middleware.Base64Signature,
			Secrets:  []string{"old-secret", "new-secret"},
		}).Post("/hook", text("ok"))
	})

	postRaw(client, "/hook", body, map[string]string{
		"X-Webhook-Sig": signBase64("old-secret", []byte(body)),
	}).AssertOK()
	postRaw(client, "/hook", body, map[string]string{
		"X-Webhook-Sig": signBase64("new-secret", []byte(body)),
	}).AssertOK()
	postRaw(client, "/hook", body, map[string]string{
		"X-Webhook-Sig": signBase64("unknown-secret", []byte(body)),
	}).AssertForbidden()
}

func TestVerifyHMACValidatesTimestampAndReplayWindow(t *testing.T) {
	const secret = "slack-secret"
	body := `{"type":"event_callback"}`
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	client, clock := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Header:          "X-Slack-Signature",
			Prefix:          "v0=",
			TimestampHeader: "X-Slack-Request-Timestamp",
			Tolerance:       5 * time.Minute,
			Secret:          secret,
			Message: func(r *web.Request, raw []byte) ([]byte, error) {
				return []byte("v0:" + r.Header.Get("X-Slack-Request-Timestamp") + ":" + string(raw)), nil
			},
		}).Post("/hook", text("ok"))
	})
	clock.StopAt(now)

	makeHeaders := func(ts time.Time) map[string]string {
		tsStr := strconv.FormatInt(ts.Unix(), 10)
		payload := []byte("v0:" + tsStr + ":" + body)

		return map[string]string{
			"X-Slack-Request-Timestamp": tsStr,
			"X-Slack-Signature":         "v0=" + signHex(secret, payload),
		}
	}

	postRaw(client, "/hook", body, makeHeaders(now.Add(-2*time.Minute))).AssertOK()
	postRaw(client, "/hook", body, makeHeaders(now.Add(-6*time.Minute))).AssertForbidden()
	postRaw(client, "/hook", body, makeHeaders(now.Add(6*time.Minute))).AssertForbidden()
	postRaw(client, "/hook", body, map[string]string{
		"X-Slack-Request-Timestamp": "not-a-timestamp",
		"X-Slack-Signature":         "v0=" + signHex(secret, []byte(body)),
	}).AssertForbidden()
}

func TestVerifyHMACSupportsCustomExtractHookAndBodyLimits(t *testing.T) {
	const secret = "stripe-secret"
	body := `{"id":"evt_123"}`
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	client, clock := serveWebhook(t, func(route *routing.Router) {
		route.Middleware(middleware.VerifyHMAC{
			Secret:    secret,
			Tolerance: 5 * time.Minute,
			Extract: func(r *web.Request) ([]string, time.Time, error) {
				var ts time.Time
				var sigs []string
				for part := range strings.SplitSeq(r.Header.Get("Stripe-Signature"), ",") {
					k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
					if !ok {
						continue
					}
					switch k {
					case "t":
						if sec, err := strconv.ParseInt(v, 10, 64); err == nil {
							ts = time.Unix(sec, 0).UTC()
						}
					case "v1":
						sigs = append(sigs, v)
					}
				}

				return sigs, ts, nil
			},
			Message: func(r *web.Request, raw []byte) ([]byte, error) {
				for part := range strings.SplitSeq(r.Header.Get("Stripe-Signature"), ",") {
					k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
					if k == "t" {
						return []byte(v + "." + string(raw)), nil
					}
				}

				return raw, nil
			},
		}).Limits(web.Limits{Body: 64}).Post("/hook", text("ok"))
	})
	clock.StopAt(now)

	tsStr := strconv.FormatInt(now.Unix(), 10)
	sig := signHex(secret, []byte(tsStr+"."+body))
	postRaw(client, "/hook", body, map[string]string{
		"Stripe-Signature": "t=" + tsStr + ",v1=0000000000000000000000000000000000000000000000000000000000000000,v1=" + sig,
	}).AssertOK()

	largeBody := `{"data":"` + strings.Repeat("a", 128) + `"}`
	largeSig := signHex(secret, []byte(tsStr+"."+largeBody))
	postRaw(client, "/hook", largeBody, map[string]string{
		"Stripe-Signature": "t=" + tsStr + ",v1=" + largeSig,
	}).AssertStatus(http.StatusRequestEntityTooLarge)
}
