package laraveltest_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/laraveltest"
	"go.laravel.com/web"
)

func TestATicksLinesNameTheTick(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(web.LogHandler(slog.NewTextHandler(&logs, nil)))
	client := laraveltest.New(t, laravel.Options{Ticks: []laravel.Tick{{
		Name:  "flush-view-counts",
		Every: time.Minute,
		Run: func(ctx context.Context) error {
			logger.InfoContext(ctx, "Flushed.")

			return nil
		},
	}}})

	if err := client.Tick("flush-view-counts"); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(logs.String(), `msg=Flushed. tick=flush-view-counts`) {
		t.Errorf("the tick logged %q", logs.String())
	}
}
