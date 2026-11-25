// Package schedule defines an application's recurring tasks, such as a
// nightly report or an hourly cleanup, in Go rather than in one cron entry
// per task.
//
// An application defines its tasks in a function that [laravel.Options]
// names in its Schedule field. The function receives the [Schedule], and a
// context that carries the application, for its configuration:
//
//	func Schedule(ctx context.Context, s *schedule.Schedule) {
//		s.Call("prune-recent-users", func(ctx context.Context) error {
//			_, err := db.Table("recent_users").Delete(ctx)
//
//			return err
//		}).Daily()
//
//		s.Command("emails:send --force").Weekdays().At("08:00")
//	}
//
// The schedule:run command runs the tasks that are due in the current
// minute, so a server needs one cron entry that runs it every minute. In
// development, schedule:work runs it every minute instead. See the
// scheduling guide for each of the task's settings.
//
// [laravel.Options]: https://pkg.go.dev/github.com/laravel/go-framework#Options
package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode"

	"github.com/laravel/go-framework/cache"
	"github.com/laravel/go-framework/event"
)

// A Schedule holds an application's tasks, in the order they were added.
// Each call adds a task, so the same command may be scheduled twice with
// different settings.
type Schedule struct {
	config Config
	tasks  []*Task
}

// Config is what a schedule's tasks run with. The laravel package builds
// the application's schedule, so applications don't need it.
type Config struct {
	// Cache holds the locks of [Task.WithoutOverlapping] and
	// [Task.OnOneRunner], and the signal of [Schedule.Interrupt].
	Cache *cache.Cache
	// Events receives the events in this package as tasks run. Nil
	// dispatches none.
	Events *event.Dispatcher
	// Logger receives the tasks' errors.
	Logger *slog.Logger
	// Environment is the application's environment, which
	// [Task.Environments] matches.
	Environment string
	// BasePath is the directory that programs run in, and that output
	// files' relative paths start at.
	BasePath string
	// Commands are the names of the commands [Schedule.Command] may
	// schedule.
	Commands []string
	// RunCommand runs one of the application's commands, args[0], with the
	// rest of args, and writes what it prints to output, which may be nil.
	// It returns the command's exit status.
	RunCommand func(ctx context.Context, args []string, output io.Writer) (int, error)
	// Dispatch pushes a job onto the application's queue.
	Dispatch func(ctx context.Context, job any) error
	// Output returns where a command, program, or shell command without an
	// output file writes, such as Laravel Cloud's Logs page, or nil to
	// discard what it prints. Nil discards every such task's output.
	Output func() io.WriteCloser
	// Unit starts a unit of work for one run of a task, such as with fresh
	// feature values and values that laravel.Once remembers. Nil runs
	// every task in the run's ctx.
	Unit func(ctx context.Context) context.Context
}

// New returns an empty schedule whose tasks run with config.
func New(config Config) *Schedule {
	if config.Logger == nil {
		config.Logger = slog.Default()
	}

	return &Schedule{config: config}
}

// UseCache keeps the locks of [Task.WithoutOverlapping] and
// [Task.OnOneRunner], and the signal of [Schedule.Interrupt], in c, in place of the application's cache, such as when
// CACHE_STORE names a store that only one process sees:
//
//	s.UseCache(cache.Named(ctx, "database"))
//
// It applies to every task of the schedule, whichever order you call it in.
func (s *Schedule) UseCache(c *cache.Cache) {
	s.config.Cache = c
}

// Cache returns the cache that holds the tasks' locks and the interrupt
// signal.
func (s *Schedule) Cache() *cache.Cache {
	return s.config.Cache
}

// Call schedules a function, named name in schedule:list, events, and the
// log:
//
//	s.Call("prune-recent-users", func(ctx context.Context) error {
//		_, err := db.Table("recent_users").Delete(ctx)
//
//		return err
//	}).Daily()
//
// The function runs in the schedule:run process, so a deploy can stop it
// partway through. Dispatch a job from it, or schedule one with
// [Schedule.Job], for work that takes more than a few seconds. Its error
// and its panic fail the task.
func (s *Schedule) Call(name string, run func(ctx context.Context) error) *Task {
	task := newTask(runFunc, name)
	task.run = run

	return s.add(task)
}

// Command schedules one of the application's commands. Write the command
// line as you'd type it after go run .: it's split into words as a shell
// splits them, but without a shell, so $HOME and * stay as written. args
// follow the command line's words exactly as given, so they suit values the
// application computes:
//
//	s.Command("emails:send Taylor --force").DailyAt("08:00")
//	s.Command("backup:run --disk", config.From(ctx).Filesystems.Default).Daily()
//
// schedule:run runs the command in a new process of the application, with
// --no-interaction, in the application's base path. Tests run it in their
// own process.
func (s *Schedule) Command(line string, args ...string) *Task {
	line = strings.TrimSpace(line)
	words, err := split(line)
	task := newTask(runCommand, line)
	if err != nil {
		task.fail("the command line %q %v", line, err)
	} else if len(words) == 0 {
		task.fail("the command line is empty")
	} else {
		task.command, task.args = words[0], append(words[1:], args...)
	}
	if len(args) > 0 {
		task.name = strings.TrimSpace(line + " " + strings.Join(quoted(args), " "))
	}

	return s.add(task)
}

// Exec schedules another program, run without a shell, with exactly these
// arguments, in the application's base path:
//
//	s.Exec("node", "scripts/report.js").Hourly()
func (s *Schedule) Exec(program string, args ...string) *Task {
	task := newTask(runProgram, strings.Join(quoted(append([]string{program}, args...)), " "))
	task.command, task.args = program, args

	return s.add(task)
}

// Shell schedules a command line that the system's shell runs, sh -c on
// Unix and cmd /C on Windows, for pipes and redirects:
//
//	s.Shell("node scripts/report.js | gzip > storage/report.gz").Daily()
//
// Pass it only command lines you wrote, never a user's input.
func (s *Schedule) Shell(script string) *Task {
	task := newTask(runShell, script)
	task.command = script

	return s.add(task)
}

// Job schedules a job, which the scheduler pushes onto the application's
// queue for a worker to run:
//
//	s.Job(jobs.SendWeeklyDigest{}).WeeklyOn(time.Monday, "08:00")
func (s *Schedule) Job(job any) *Task {
	task := newTask(runJob, fmt.Sprintf("%T", job))
	task.job = job

	return s.add(task)
}

func (s *Schedule) add(task *Task) *Task {
	s.tasks = append(s.tasks, task)

	return task
}

// Check reports every task that can't run, such as one with a time that
// isn't a time, or one that names a command the application doesn't have.
func (s *Schedule) Check() error {
	var errs []error
	for _, task := range s.tasks {
		errs = append(errs, task.check(s.config.Commands))
	}

	return errors.Join(errs...)
}

// Tasks describes the schedule's tasks, in the order they were added.
func (s *Schedule) Tasks() []TaskInfo {
	infos := make([]TaskInfo, len(s.tasks))
	for i, task := range s.tasks {
		infos[i] = task.info()
	}

	return infos
}

// split splits a command line into words as a POSIX shell does, without
// expanding anything. A word that starts with # starts a comment.
func split(line string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	var quote rune
	escaped := false
	for _, r := range line {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case quote == '\'':
			if r == '\'' {
				quote = 0
			} else {
				word.WriteRune(r)
			}
		case quote == '"':
			switch r {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(r)
			}
		case r == '\\':
			escaped, inWord = true, true
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case unicode.IsSpace(r):
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case r == '#' && !inWord:
			return words, nil
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 || escaped {
		return nil, errors.New("has an unmatched quote or escape")
	}
	if inWord {
		words = append(words, word.String())
	}

	return words, nil
}

// quoted quotes the arguments that a shell would split or expand.
func quoted(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		if arg != "" && !strings.ContainsFunc(arg, func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_./:=,@%+", r)
		}) {
			out[i] = arg
			continue
		}
		out[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
	}

	return out
}
