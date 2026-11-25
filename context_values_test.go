package laravel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/log"
	"go.laravel.com/queue"
	"go.laravel.com/routing"
	"go.laravel.com/web"
)

// tenantJob notes the context values it runs with, and fails when Fail is
// set.
type tenantJob struct {
	Key  string
	Fail bool
}

func (j tenantJob) Handle(ctx context.Context) error {
	tenant, _ := log.Value(ctx, "tenant")
	impersonator, _ := log.Hidden[int64](ctx, "impersonator")
	note(j.Key, fmt.Sprintf("tenant=%s impersonator=%d", tenant, impersonator))
	if j.Fail {
		return errors.New("the invoice couldn't be sent")
	}

	return nil
}

// lockedBuffer is a log destination that the worker and the test share.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

func TestContextValuesCrossIntoQueuedJobsAndTheirLogLines(t *testing.T) {
	eachDatabase(t, func(t *testing.T, cfg *config.Config, conn *db.DB) {
		useQueueTables(t, cfg, conn)
		var logs lockedBuffer
		options := queueOptions(cfg)
		options.Jobs = append(slices.Clone(options.Jobs), tenantJob{})
		options.Logger = slog.New(web.LogHandler(slog.NewTextHandler(&logs, nil)))
		client := laraveltest.New(t, options)

		key := noteKey(t)
		ctx := log.With(client.Context(), "tenant", "acme")
		ctx = log.WithHidden(ctx, "impersonator", int64(7))
		if _, err := queue.NewChain(tenantJob{Key: key}, tenantJob{Key: key, Fail: true}).Dispatch(ctx); err != nil {
			t.Fatal(err)
		}

		client.Command("queue:work --stop-when-empty").AssertSuccessful()

		want := []string{"tenant=acme impersonator=7", "tenant=acme impersonator=7"}
		if got := noted(key); !slices.Equal(got, want) {
			t.Errorf("the chain's jobs ran with %q, want %q", got, want)
		}
		failure := ""
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, "the invoice couldn't be sent") {
				failure = line
			}
		}
		for _, want := range []string{"job=go.laravel.com_test.tenantJob job_id=", "tenant=acme"} {
			if !strings.Contains(failure, want) {
				t.Errorf("the failure was logged as %q, want it to contain %q\n%s", failure, want, logs.String())
			}
		}
		if strings.Contains(logs.String(), "impersonator") || strings.Contains(logs.String(), "command=queue:work") {
			t.Errorf("the log shows a hidden value or the worker's command:\n%s", logs.String())
		}
	})
}

func TestAReportedErrorCarriesTheValuesThatMiddlewareAdded(t *testing.T) {
	var logs lockedBuffer
	var reported []slog.Attr
	identify := web.MiddlewareFunc(func(r *web.Request, next web.Next) *web.Response {
		return next(r.WithContext(log.With(r, "tenant", "acme")))
	})
	client := laraveltest.New(t, laravel.Options{
		Logger: slog.New(web.LogHandler(slog.NewTextHandler(&logs, nil))),
		Errors: web.Errors{Report: func(ctx context.Context, err error) { reported = log.Attrs(ctx) }},
		Routes: laravel.Routes{API: func(route *routing.Router, _ *config.Config) {
			route.Middleware(identify).Get("/invoices", func(r *web.Request) *web.Response {
				return web.Fail(errors.New("the invoice store is down"))
			})
		}},
	})

	client.Get("/api/invoices").AssertStatus(500)

	if !strings.Contains(logs.String(), `msg="the invoice store is down" method=GET path=/api/invoices location=`) ||
		!strings.Contains(logs.String(), "request_id=") ||
		!strings.Contains(logs.String(), "tenant=acme") {
		t.Errorf("the error was logged as:\n%s", logs.String())
	}
	if len(reported) != 1 || reported[0].String() != "tenant=acme" {
		t.Errorf("the report hook read %v", reported)
	}
}
