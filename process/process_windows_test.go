package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
	gounsafe "unsafe"

	"golang.org/x/sys/windows"
)

// Killing a process that has already exited leaves the programs it left in
// the background running, since its run reports a normal exit. A timeout,
// Stop, or the end of the context can land just as the process exits.
func TestKillingAProcessThatHasAlreadyExitedLeavesWhatItStartedRunning(t *testing.T) {
	dir := t.TempDir()
	process := shell(t.Context(), `start /b cmd /C "ping -n 2 127.0.0.1 >nul & echo late> late.txt"`)
	process.Dir = dir
	tree := prepare(process)
	defer tree.close()
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	tree.add(process)
	if err := process.Wait(); err != nil {
		t.Fatal(err)
	}

	if err := tree.kill(process); err == nil {
		t.Fatal("killing a process that had exited succeeded")
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "late.txt")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("killing the process that had exited stopped the program it left in the background")
		}
	}
}

// A run closes the job that it makes for its process, whether or not the
// program starts.
func TestARunClosesItsJobWhetherOrNotTheProgramStarts(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{BasePath: dir})
	runs := map[string]func() error{
		"started": func() error {
			_, err := r.Shell(t.Context(), "exit 0")
			return err
		},
		"not started": func() error {
			var notStarted *StartError
			if _, err := r.Run(t.Context(), filepath.Join(dir, "missing.exe")); !errors.As(err, &notStarted) {
				return fmt.Errorf("got %v, want a *StartError", err)
			}

			return nil
		},
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			// Running several at once first makes the runtime start the
			// threads that runs block on, each with handles of its own.
			var wg sync.WaitGroup
			for range 10 {
				wg.Go(func() { _ = run() })
			}
			wg.Wait()

			before := handles(t)
			for range 20 {
				if err := run(); err != nil {
					t.Fatal(err)
				}
			}
			if grown := handles(t) - before; grown >= 15 {
				t.Errorf("20 runs left %d more handles open", grown)
			}
		})
	}
}

var getProcessHandleCount = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")

// handles returns how many handles the test process has open.
func handles(t *testing.T) int {
	t.Helper()
	var count uint32
	if ok, _, err := getProcessHandleCount.Call(uintptr(windows.CurrentProcess()), uintptr(gounsafe.Pointer(&count))); ok == 0 {
		t.Fatal(err)
	}

	return int(count)
}
