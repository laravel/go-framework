package redis

import (
	"context"
	"errors"
	"testing"

	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

func TestTracingHookRecordsCommandsAndPipelinesWithoutArguments(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	tracer := provider.Tracer("test")
	ctx, parent := tracer.Start(telemetry.WithTracer(context.Background(), tracer), "request")
	hook := tracingHook{}

	get := goredis.NewStringCmd(ctx, "get", "secret-key")
	if err := hook.ProcessHook(func(context.Context, goredis.Cmder) error { return goredis.Nil })(ctx, get); !errors.Is(err, goredis.Nil) {
		t.Fatalf("get err = %v, want redis.Nil", err)
	}

	setErr := errors.New("READONLY You can't write against a read only replica")
	set := goredis.NewStatusCmd(ctx, "set", "secret-key", "secret-val")
	if err := hook.ProcessHook(func(context.Context, goredis.Cmder) error { return setErr })(ctx, set); !errors.Is(err, setErr) {
		t.Fatalf("set err = %v, want %v", err, setErr)
	}

	cmds := []goredis.Cmder{
		goredis.NewStringCmd(ctx, "get", "a"),
		goredis.NewStatusCmd(ctx, "set", "b", "c"),
	}
	if err := hook.ProcessPipelineHook(func(context.Context, []goredis.Cmder) error { return nil })(ctx, cmds); err != nil {
		t.Fatalf("pipeline err = %v", err)
	}

	parent.End()

	spans := exporter.GetSpans()
	var getSpan, setSpan, pipeSpan *tracetest.SpanStub
	for i := range spans {
		switch spans[i].Name {
		case "GET":
			getSpan = &spans[i]
		case "SET":
			setSpan = &spans[i]
		case "PIPELINE":
			pipeSpan = &spans[i]
		}
	}
	if getSpan == nil || setSpan == nil || pipeSpan == nil {
		t.Fatalf("missing expected spans in %+v", spans)
	}

	if getSpan.SpanKind != trace.SpanKindClient || getSpan.Status.Code == codes.Error {
		t.Errorf("GET span kind=%v status=%v, want client and unset (redis.Nil is not an error)", getSpan.SpanKind, getSpan.Status)
	}
	if setSpan.Status.Code != codes.Error || setSpan.Status.Description != setErr.Error() {
		t.Errorf("SET span status=%v, want error %q", setSpan.Status, setErr.Error())
	}
	if pipeSpan.SpanKind != trace.SpanKindClient || pipeSpan.Status.Code == codes.Error {
		t.Errorf("PIPELINE span kind=%v status=%v, want client and unset", pipeSpan.SpanKind, pipeSpan.Status)
	}

	for _, s := range []*tracetest.SpanStub{getSpan, setSpan, pipeSpan} {
		attrs := map[string]attribute.Value{}
		for _, kv := range s.Attributes {
			attrs[string(kv.Key)] = kv.Value
		}
		if attrs["db.system.name"].AsString() != "redis" {
			t.Errorf("%s db.system.name = %q, want redis", s.Name, attrs["db.system.name"].AsString())
		}
		if attrs["db.operation.name"].AsString() != s.Name {
			t.Errorf("%s db.operation.name = %q, want %s", s.Name, attrs["db.operation.name"].AsString(), s.Name)
		}
		for k, v := range attrs {
			if k == "secret-key" || v.AsString() == "secret-key" || v.AsString() == "secret-val" {
				t.Errorf("%s leaked command argument in %s=%q", s.Name, k, v.AsString())
			}
		}
	}

	// Outside an active span, commands record nothing.
	exporter.Reset()
	untracedCtx := telemetry.WithTracer(context.Background(), tracer)
	_ = hook.ProcessHook(func(context.Context, goredis.Cmder) error { return nil })(untracedCtx, get)
	if got := exporter.GetSpans(); len(got) != 0 {
		t.Errorf("untraced Redis command recorded %d spans, want 0", len(got))
	}
}
