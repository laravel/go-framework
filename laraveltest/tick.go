package laraveltest

import (
	"log/slog"

	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/scope"
	"go.laravel.com/internal/telemetry"
	"go.laravel.com/internal/values"
)

// Tick runs the application's scheduled tick named name once and returns its
// error:
//
//	if err := client.Tick("flush-view-counts"); err != nil {
//		t.Fatal(err)
//	}
//
// The tick executes with [Client.Context], so its queries share the client's
// transaction under [RefreshDatabase], and its log entries include the tick
// name attribute just as the server adds it. Tick fails the test if the
// application has no tick named name.
func (c *Client) Tick(name string) error {
	c.t.Helper()

	for _, tick := range c.app.Ticks() {
		if tick.Name != name {
			continue
		}

		ctx := values.WithEntry(c.Context(), slog.String("tick", name))
		var span trace.Span
		if tracer := telemetry.Tracer(ctx); tracer != nil {
			ctx, span = tracer.Start(ctx, tick.Name)
		}

		ctx, finish := scope.WithFinish(ctx)
		defer finish.Close(ctx)
		err := tick.Run(ctx)
		if span != nil {
			telemetry.End(span, err)
		}

		return err
	}
	c.t.Fatalf("laraveltest: the application has no tick named %q", name)

	return nil
}
