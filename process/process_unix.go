//go:build unix

package process

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

const shellProgram = "sh"

func shell(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", script)
}

// prepare makes the process lead a new process group, so signals reach
// everything it starts.
func prepare(process *exec.Cmd) job {
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	return job{}
}

// job is empty on Unix, where the process group holds everything that a
// process starts.
type job struct{}

func (job) add(*exec.Cmd) {}

func (job) close() {}

func (job) kill(process *exec.Cmd) error {
	err := syscall.Kill(-process.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}

	return err
}

func terminate(process *exec.Cmd) error {
	return signal(process, syscall.SIGTERM)
}

func signal(process *exec.Cmd, sig os.Signal) error {
	number, ok := sig.(syscall.Signal)
	if !ok {
		return fmt.Errorf("process: %v isn't a Unix signal", sig)
	}
	if err := syscall.Kill(-process.Process.Pid, number); err != nil {
		return fmt.Errorf("process: can't send %v to %d: %w", sig, process.Process.Pid, err)
	}

	return nil
}
