package process

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

const shellProgram = "cmd"

// shell runs script with cmd /S /C. cmd splits its own command line, so the
// script goes as written, and /S strips only the quotes around it.
func shell(ctx context.Context, script string) *exec.Cmd {
	process := exec.CommandContext(ctx, "cmd")
	process.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /S /C "` + script + `"`}

	return process
}

// A job is a Windows job object that holds a process and every process it
// starts, even one whose parent has already exited, so that kill ends them
// all, as the process group does on Unix. Windows nests jobs, so this works
// when the application itself runs in a job that forbids breakaway.
//
// The job forbids breakaway too, so a program that starts a child with
// CREATE_BREAKAWAY_FROM_JOB gets "Access is denied", where a Unix program may
// leave its process group with setsid. Allowing breakaway would let the sh of
// Git for Windows start native programs outside the job, out of kill's reach.
//
// Symfony's Process, which Laravel's uses, runs taskkill /F /T instead. That
// finds a process's children through their parent's ID, so it misses one
// whose parent has exited, and it starts another program on every kill. A
// process joins its job just after it starts, so a program that it starts in
// that moment stays outside the job. Closing that gap would take starting the
// process suspended.
//
// The job doesn't have JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE, so closing it
// once the process has exited leaves the programs that the process left in
// the background running, as they do on Unix.
type job windows.Handle

// prepare returns a new job for the process. If Windows can't make one, or
// can't add the process to it, kill ends only the process.
func prepare(*exec.Cmd) job {
	handle, _ := windows.CreateJobObject(nil, nil)

	return job(handle)
}

// add adds the process, which has started, to j.
func (j job) add(process *exec.Cmd) {
	_ = process.Process.WithHandle(func(handle uintptr) {
		_ = windows.AssignProcessToJobObject(windows.Handle(j), windows.Handle(handle))
	})
}

// kill ends the process and then the rest of j. If the process has already
// exited, as when a timeout lands just as it does, kill fails and leaves the
// rest of j running: the run then reports a normal exit, and the programs
// left in the background after a normal exit keep running.
func (j job) kill(process *exec.Cmd) error {
	if err := process.Process.Kill(); err != nil {
		return err
	}
	_ = windows.TerminateJobObject(windows.Handle(j), 1)

	return nil
}

// close closes j. A caller may close j once [exec.Cmd.Wait] has returned,
// since Wait returns only after any call to kill has.
func (j job) close() {
	if j != 0 {
		_ = windows.CloseHandle(windows.Handle(j))
	}
}

func terminate(*exec.Cmd) error {
	return errors.ErrUnsupported
}

func signal(*exec.Cmd, os.Signal) error {
	return errors.New("process: Windows doesn't support signals")
}
