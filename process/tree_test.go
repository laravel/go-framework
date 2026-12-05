package process_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.laravel.com/process"
)

// Killing a process also kills the programs it started, even one whose
// parent has already exited, whether a timeout or Stop kills it.
func TestKillingAProcessKillsWhatItStartedEvenOnceTheirParentHasExited(t *testing.T) {
	// The script starts a program through a shell that exits at once, and
	// then waits. The program writes "started", and late.txt a second later.
	script := `sh -c '(echo started; sleep 1; echo late > late.txt) &'; sleep 30`
	if runtime.GOOS == "windows" {
		script = `cmd /C start /b cmd /C "echo started& ping -n 2 127.0.0.1 >nul & echo late> late.txt" & ping -n 30 127.0.0.1 >nul`
	}
	kills := map[string]func(t *testing.T, r *process.Runner) string{
		"timeout": func(t *testing.T, r *process.Runner) string {
			_, err := r.Timeout(500*time.Millisecond).Shell(t.Context(), script)
			var timedOut *process.TimeoutError
			if !errors.As(err, &timedOut) {
				t.Fatalf("got %v, want a *process.TimeoutError", err)
			}

			return timedOut.Result.Output
		},
		"Stop": func(t *testing.T, r *process.Runner) string {
			running, err := r.Timeout(0).StartShell(t.Context(), script)
			if err != nil {
				t.Fatal(err)
			}
			running.WaitUntil(t.Context(), func(chunk string) bool { return strings.Contains(chunk, "started") })
			res, err := running.Stop(time.Second)
			if err != nil {
				t.Fatal(err)
			}

			return res.Output
		},
	}
	for name, kill := range kills {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()

			output := kill(t, process.New(process.Options{BasePath: dir}))
			if !strings.Contains(output, "started") {
				t.Fatalf("the program hadn't started when the script was killed: %q", output)
			}
			time.Sleep(2 * time.Second)
			if _, err := os.Stat(filepath.Join(dir, "late.txt")); err == nil {
				t.Error("the program the script started kept running after the script was killed")
			}
		})
	}
}

// A program that a script leaves running in the background keeps running
// after the script exits, as it would in a terminal.
func TestAProgramLeftInTheBackgroundKeepsRunning(t *testing.T) {
	dir := t.TempDir()
	script := `(sleep 1; echo late > late.txt) &`
	if runtime.GOOS == "windows" {
		script = `start /b cmd /C "ping -n 2 127.0.0.1 >nul & echo late> late.txt"`
	}

	if _, err := process.New(process.Options{BasePath: dir}).Shell(t.Context(), script); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "late.txt")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the program left in the background stopped when the script exited")
		}
	}
}
