package scope_test

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"go.laravel.com/internal/scope"
)

type logged struct{ logger *slog.Logger }

func (a logged) Logger() *slog.Logger { return a.logger }

func TestLoggerIsTheApplicationsOrElseTheDefault(t *testing.T) {
	own := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))

	if got := scope.Logger(scope.With(t.Context(), logged{own})); got != own {
		t.Errorf("Logger returned %p for an application's context, want its logger %p", got, own)
	}
	if got := scope.Logger(context.Background()); got != slog.Default() {
		t.Errorf("Logger returned %p outside an application, want slog.Default()", got)
	}
}
