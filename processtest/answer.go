package processtest

import (
	"fmt"
	"sync"

	"go.laravel.com/process"
)

// An Answer is how a fake answers a process: a [Result], a [Sequence],
// [TimedOut], [FailedToStart], or an [AnswerFunc].
type Answer interface {
	answer(cmd *process.Command) (*process.Result, error)
}

// A Result is a faked process's result: what it writes, and its exit code.
// The zero Result succeeds with no output. A non-zero ExitCode makes the
// run's result failed, as a real process's would.
type Result struct {
	Output      string
	ErrorOutput string
	ExitCode    int
}

func (r Result) answer(cmd *process.Command) (*process.Result, error) {
	return &process.Result{Command: cmd.String(), ExitCode: r.ExitCode, Output: r.Output, ErrorOutput: r.ErrorOutput}, nil
}

// TimedOut returns an answer that runs past the process's timeout, after
// writing result's output. The run fails with a [*process.TimeoutError]
// whose Result holds that output.
func TimedOut(result Result) Answer {
	return timedOut{result}
}

type timedOut struct {
	result Result
}

func (a timedOut) answer(cmd *process.Command) (*process.Result, error) {
	res, _ := a.result.answer(cmd)
	res.ExitCode = -1
	timeout, idle := cmd.Timeout, false
	if timeout == 0 && cmd.IdleTimeout > 0 {
		timeout, idle = cmd.IdleTimeout, true
	}

	return nil, &process.TimeoutError{Result: res, Timeout: timeout, Idle: idle}
}

// FailedToStart returns an answer that can't start, as a program that
// isn't installed can't. The run fails with a [*process.StartError] that
// wraps err, such as exec.ErrNotFound.
func FailedToStart(err error) Answer {
	return failedToStart{err}
}

type failedToStart struct {
	err error
}

func (a failedToStart) answer(cmd *process.Command) (*process.Result, error) {
	return nil, &process.StartError{Command: cmd.String(), Dir: cmd.Dir, Err: a.err}
}

// AnswerFunc answers each process with the answer it returns, for when the
// answer depends on the command:
//
//	processtest.AnswerFunc(func(cmd *process.Command) processtest.Answer {
//		return processtest.Result{Output: fmt.Sprintf("%d\n", strings.Count(cmd.Input, "\n"))}
//	})
type AnswerFunc func(cmd *process.Command) Answer

func (f AnswerFunc) answer(cmd *process.Command) (*process.Result, error) {
	return f(cmd).answer(cmd)
}

// A Sequence answers each run with the next of its answers.
type Sequence struct {
	mu        sync.Mutex
	answers   []Answer
	whenEmpty Answer
}

// NewSequence returns a sequence of these answers, such as one that times
// out and then succeeds:
//
//	processtest.NewSequence(processtest.TimedOut(processtest.Result{}), processtest.Result{Output: "Synced\n"})
//
// Once it runs out, its runs fail with [process.ErrNotFaked], unless it
// has an answer for [Sequence.WhenEmpty].
func NewSequence(answers ...Answer) *Sequence {
	return &Sequence{answers: answers}
}

// WhenEmpty answers with answer once every other answer is used, in place
// of failing.
func (s *Sequence) WhenEmpty(answer Answer) *Sequence {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.whenEmpty = answer

	return s
}

func (s *Sequence) answer(cmd *process.Command) (*process.Result, error) {
	next := s.next()
	if next == nil {
		return nil, fmt.Errorf("%w: the fake sequence for `%s` has no answers left: add more, or one for WhenEmpty", process.ErrNotFaked, cmd)
	}

	return next.answer(cmd)
}

// next takes the sequence's next answer, which answers without the lock.
func (s *Sequence) next() Answer {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.answers) == 0 {
		return s.whenEmpty
	}
	next := s.answers[0]
	s.answers = s.answers[1:]

	return next
}
