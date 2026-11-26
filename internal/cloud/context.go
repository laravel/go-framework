package cloud

import (
	"context"
	"strings"
	"sync"
	"time"

	"go.laravel.com/config"
	"go.laravel.com/internal/scope"
	"go.laravel.com/str"
)

// The hidden context values that carry what Laravel Cloud ties a queued
// job's errors to: the trace ID of the request or command that dispatched
// it, and the user who was logged in.
const (
	TraceID = "laravel_cloud_trace_id"
	UserID  = "laravel_cloud_user_id"
)

// A Command is a console command, as Laravel Cloud's exceptions page shows
// it.
type Command struct {
	StartedAt time.Time
	Name      string
	// Line is the command line, with the configured options redacted.
	Line string
	// Entry is the function the work runs, such as a command's Run method,
	// whose line a trace without frames of its own starts at, or nil.
	Entry any
}

// A Task is a scheduled task, as Laravel Cloud's exceptions page shows it.
type Task struct {
	StartedAt          time.Time
	Name               string
	Cron               string
	Timezone           string
	RepeatSeconds      int
	WithoutOverlapping bool
	OnOneServer        bool
	// Entry is the function the work runs, such as a command's Run method,
	// whose line a trace without frames of its own starts at, or nil.
	Entry any
}

// A Job is one attempt of a queued job, as Laravel Cloud's exceptions page
// shows it.
type Job struct {
	StartedAt  time.Time
	Attempt    int
	AttemptID  string
	UUID       string
	Name       string
	Connection string
	Queue      string
	// Entry is the function the work runs, such as a command's Run method,
	// whose line a trace without frames of its own starts at, or nil.
	Entry any
}

type (
	stackKey    struct{}
	commandKey  struct{}
	taskKey     struct{}
	jobKey      struct{}
	reportIDKey struct{}
	requestKey  struct{}
)

// WithCommand returns ctx running the command.
func WithCommand(ctx context.Context, command Command) context.Context {
	return context.WithValue(ctx, commandKey{}, &command)
}

// WithTask returns ctx running the scheduled task.
func WithTask(ctx context.Context, task Task) context.Context {
	return context.WithValue(ctx, taskKey{}, &task)
}

// WithJob returns ctx running the job's attempt, with an attempt ID of its
// own.
func WithJob(ctx context.Context, job Job) context.Context {
	job.AttemptID = str.UUID7()

	return context.WithValue(ctx, jobKey{}, &job)
}

func commandOf(ctx context.Context) *Command {
	command, _ := ctx.Value(commandKey{}).(*Command)

	return command
}

func taskOf(ctx context.Context) *Task {
	task, _ := ctx.Value(taskKey{}).(*Task)

	return task
}

func jobOf(ctx context.Context) *Job {
	job, _ := ctx.Value(jobKey{}).(*Job)

	return job
}

// WithStack returns ctx reporting a panic whose goroutine had stack, as
// debug.Stack writes it, for a panic that package web's own PanicError
// doesn't hold.
func WithStack(ctx context.Context, stack []byte) context.Context {
	return context.WithValue(ctx, stackKey{}, stack)
}

// Stack returns the stack that WithStack gave ctx, or nil.
func Stack(ctx context.Context) []byte {
	stack, _ := ctx.Value(stackKey{}).([]byte)

	return stack
}

// WithReportID returns ctx with a new ID for the error it reports, which a
// failed job's event shares with the error's report, or ctx itself when its
// application doesn't report errors to Laravel Cloud.
func WithReportID(ctx context.Context) context.Context {
	if app, ok := scope.Find[interface{ Config() *config.Config }](ctx); !ok || app.Config().Cloud.Exceptions == nil {
		return ctx
	}

	return context.WithValue(ctx, reportIDKey{}, str.UUID7())
}

// ReportID returns the ID that WithReportID gave ctx, or "".
func ReportID(ctx context.Context) string {
	id, _ := ctx.Value(reportIDKey{}).(string)

	return id
}

// WithRequestID returns ctx serving the request that Laravel Cloud's proxy
// gave id in its Cloud-Request-ID header.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestKey{}, id)
}

// RequestID returns the Cloud-Request-ID of the request ctx serves, or "".
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestKey{}).(string)

	return id
}

// CommandTraceID returns the trace ID of the process's command:
// commandUUID, the LARAVEL_CLOUD_COMMAND_UUID that Laravel Cloud ran it
// with, or one ID for the process when Laravel Cloud didn't start it.
func CommandTraceID(commandUUID string) string {
	if commandUUID != "" {
		return strings.TrimPrefix(commandUUID, "comm-")
	}

	return generatedTraceID()
}

var generatedTraceID = sync.OnceValue(str.UUID7)
