package redis

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"

	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"go.laravel.com/internal/telemetry"
)

// tracingHook records a client span for every Redis command and pipeline run
// inside an active trace, with the server it ran on and its database.
// Arguments and keys stay out of spans so secrets are never exported.
type tracingHook struct {
	// server is the server's address and port, or nil for a cluster, whose
	// nodes' hooks report the node each command ran on.
	server   *server
	database int
}

// A server is the address and port of a Redis server, which spans report as
// server.address and server.port.
type server struct {
	address string
	port    int
}

// serverOf returns the server that a client's options connect to.
func serverOf(options *goredis.Options) *server {
	if options.Network == "unix" {
		return &server{address: options.Addr}
	}
	host, port, err := net.SplitHostPort(options.Addr)
	if err != nil {
		return &server{address: options.Addr}
	}
	number, _ := strconv.Atoi(port)

	return &server{address: host, port: number}
}

// attributes returns the server's span attributes. A cluster node that
// announces no address of its own has none.
func (s *server) attributes() []attribute.KeyValue {
	if s.address == "" {
		return nil
	}
	attrs := []attribute.KeyValue{attribute.String("server.address", s.address)}
	if s.port > 0 {
		attrs = append(attrs, attribute.Int("server.port", s.port))
	}

	return attrs
}

func (tracingHook) DialHook(next goredis.DialHook) goredis.DialHook {
	return next
}

func (h tracingHook) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		name := strings.ToUpper(cmd.Name())
		if name == "" {
			name = "REDIS"
		}
		ctx, span := h.startSpan(ctx, name)
		err := next(ctx, cmd)
		span.end(commandError(err))

		return err
	}
}

func (h tracingHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		// go-redis wraps a transaction's commands in MULTI and EXEC.
		name := "PIPELINE"
		if len(cmds) > 0 && cmds[0].Name() == "multi" {
			name = "MULTI"
		}
		ctx, span := h.startSpan(ctx, name)
		err := next(ctx, cmds)
		span.end(commandError(err))

		return err
	}
}

// A commandSpan is the span of a command or pipeline. A cluster's span
// learns the node it ran on from the node's hook.
type commandSpan struct {
	trace.Span

	mu sync.Mutex
	// node is the node that ran the command last, piped is the node that
	// ran the pipeline last, and mixed is set when a pipeline ran on more
	// than one node, so the span names no server.
	node, piped *server
	mixed       bool
}

// startSpan starts the client span of a command or pipeline inside ctx's
// span. It returns ctx as it is and a nil span outside a span, or inside the
// span of a command that sends it: a command that dials sends the new
// connection's handshake, such as HELLO and CLIENT SETINFO, through the
// client's hooks with its own context, so the handshake is part of the
// command's span rather than spans of its own.
func (h tracingHook) startSpan(ctx context.Context, operation string) (context.Context, *commandSpan) {
	tracer := telemetry.Child(ctx)
	if tracer == nil || ctx.Value(spanKey{}) != nil {
		return ctx, nil
	}
	attrs := []attribute.KeyValue{
		attribute.String("db.system.name", "redis"),
		attribute.String("db.operation.name", operation),
		attribute.String("db.namespace", strconv.Itoa(h.database)),
	}
	if h.server != nil {
		attrs = append(attrs, h.server.attributes()...)
	}
	ctx, span := tracer.Start(ctx, operation, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	command := &commandSpan{Span: span}

	return context.WithValue(ctx, spanKey{}, command), command
}

type spanKey struct{}

// end ends the span, if any, marked as failed with err.
func (s *commandSpan) end(err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.node != nil && !s.mixed {
		s.SetAttributes(s.node.attributes()...)
	}
	s.mu.Unlock()
	if _, ok := errors.AsType[goredis.Error](err); ok {
		if errorType, _ := telemetry.Summary(err); errorType != "_OTHER" {
			s.SetAttributes(attribute.String("db.response.status_code", errorType))
		}
	}
	telemetry.End(s.Span, err)
}

// nodeHook tells the span of a cluster's command which node ran it. A
// command that a node redirects runs on another node after it, which wins.
type nodeHook struct{ node *server }

func (nodeHook) DialHook(next goredis.DialHook) goredis.DialHook {
	return next
}

func (h nodeHook) ProcessHook(next goredis.ProcessHook) goredis.ProcessHook {
	return func(ctx context.Context, cmd goredis.Cmder) error {
		if span, ok := ctx.Value(spanKey{}).(*commandSpan); ok {
			span.mu.Lock()
			span.node = h.node
			span.mu.Unlock()
		}

		return next(ctx, cmd)
	}
}

func (h nodeHook) ProcessPipelineHook(next goredis.ProcessPipelineHook) goredis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []goredis.Cmder) error {
		if span, ok := ctx.Value(spanKey{}).(*commandSpan); ok {
			span.mu.Lock()
			if span.piped != nil && *span.piped != *h.node {
				span.mixed = true
			}
			span.node, span.piped = h.node, h.node
			span.mu.Unlock()
		}

		return next(ctx, cmds)
	}
}

// commandError ignores redis.Nil, which reports a missing key rather than a
// command failure.
func commandError(err error) error {
	if errors.Is(err, goredis.Nil) {
		return nil
	}

	return err
}
