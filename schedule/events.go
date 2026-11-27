package schedule

import (
	"strings"
	"time"
)

// TaskInfo describes a scheduled task for events, hooks, and schedule:list.
type TaskInfo struct {
	kind kind
	// Name is the name set with [Task.Name] or [Schedule.Call], or else the
	// command line or job type name.
	Name string
	// Command is the console command name, external program path, or shell
	// script. It is empty for function and job tasks.
	Command string
	// Args are the arguments passed to the command or program.
	Args []string
	// Expression is the task's five-field cron expression.
	Expression string
	// Timezone is the IANA time zone name used to evaluate Expression, such as
	// UTC or America/Chicago.
	Timezone string
	// Repeat is the interval between sub-minute runs within a due minute, or 0
	// if the task runs once per due minute.
	Repeat time.Duration
	// Environments lists the environments in which the task runs. An empty
	// slice means the task runs in every environment.
	Environments []string
	// OnOneRunner reports whether the task uses a cache lock so only one
	// server runs it each minute.
	OnOneRunner bool
}

// CommandLine returns the formatted command line for the task: program
// followed by the console command and its arguments, the external program and
// its arguments, the shell script verbatim, or [TaskInfo.Name] for function
// and job tasks.
func (t TaskInfo) CommandLine(program string) string {
	switch t.kind {
	case runCommand:
		words := append([]string{t.Command}, t.Args...)
		if program != "" {
			words = append([]string{program}, words...)
		}

		return strings.Join(quoted(words), " ")
	case runProgram:
		return strings.Join(quoted(append([]string{t.Command}, t.Args...)), " ")
	case runShell:
		return t.Command
	default:
		return t.Name
	}
}

// Result describes the outcome of a single task execution and is passed to
// [Task.After], [Task.OnSuccess], and [Task.OnFailure] hooks.
type Result struct {
	// Task describes the task that ran.
	Task TaskInfo
	// ExitCode is the exit status of a command or program, or 0 for a function
	// or job that succeeded. It is -1 when a process was terminated by a
	// signal or when a function or job failed.
	ExitCode int
	// Err is the error that caused the task to fail, or nil on success. A
	// command or program that exits with a non-zero status sets Err to an
	// [*ExitError]. In [TaskFinished], Err also includes errors returned by
	// after hooks.
	Err error
	// Duration is the elapsed time spent running the task's [Task.Before]
	// hooks and body.
	Duration time.Duration
	// Output is the resolved path of the file receiving the task's output, or
	// empty if the task does not write to a file.
	Output string
}

// Succeeded reports whether the task completed without an error.
func (r Result) Succeeded() bool {
	return r.Err == nil
}

// TaskStarting is dispatched immediately before a task's [Task.Before] hooks
// and body run.
type TaskStarting struct {
	Task TaskInfo
}

// TaskFinished is dispatched after a task and its hooks finish running,
// whether the task succeeded or failed.
type TaskFinished struct {
	Result Result
}

// TaskSkipped is dispatched when a due task does not run because a [Task.When]
// or [Task.Skip] check, a [Task.Between] or [Task.UnlessBetween] window, an
// [Task.OnOneRunner] lock, or a [Task.WithoutOverlapping] lock prevented it.
type TaskSkipped struct {
	Task TaskInfo
}

// TaskFailed is dispatched when a task, one of its checks or hooks, or one of
// its cache locks returns an error. When a task runs and fails, [TaskFinished]
// is dispatched before TaskFailed.
type TaskFailed struct {
	Result Result
}
