package maintenance

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// classic is the cookie Laravel Classic sets for the secret let-me-in,
// expiring at 1794268800.
const classic = "eyJleHBpcmVzX2F0IjoxNzk0MjY4ODAwLCJtYWMiOiI2MmY3OTRlMTM5OWE1OTRhMGUwOThiZWIxYzZiNDMwN2JlY2E0YWUzMzQ0MDFkNGExMGVhNThhYTlmMDcxZTNlIn0="

func TestConcurrentWritesPublishACompleteMode(t *testing.T) {
	path := Path(t.TempDir())
	start := make(chan struct{})
	var writers sync.WaitGroup
	for i := 1; i <= 16; i++ {
		writers.Go(func() {
			<-start
			if err := Write(path, Mode{Retry: i, Refresh: 2 * i}); err != nil {
				t.Errorf("Write: %v", err)
			}
		})
	}
	close(start)
	writers.Wait()
	mode, err := Read(path)
	if err != nil || mode == nil || mode.Retry < 1 || mode.Retry > 16 || mode.Refresh != 2*mode.Retry {
		t.Fatalf("Read = %+v, %v; want one complete mode", mode, err)
	}
}

func TestTheBypassCookieMatchesLaravelClassics(t *testing.T) {
	expires := time.Unix(1794268800, 0)

	if got := BypassCookie("let-me-in", expires).Value; got != classic {
		t.Errorf("BypassCookie = %s, want %s", got, classic)
	}
	if !ValidBypass(classic, "let-me-in", expires) {
		t.Error("the cookie isn't valid at its expiry")
	}
	if ValidBypass(classic, "let-me-in", expires.Add(time.Second)) {
		t.Error("the cookie is valid after its expiry")
	}
	if ValidBypass(classic, "another-secret", expires) {
		t.Error("the cookie is valid for another secret")
	}
	if ValidBypass("not base64!", "let-me-in", expires) {
		t.Error("a malformed cookie is valid")
	}
}

func TestCurrentSeesWriteAndRemoveAtOnce(t *testing.T) {
	path := Path(t.TempDir())
	if mode, _ := Current(path); mode != nil {
		t.Fatalf("Current = %+v before down, want nil", mode)
	}

	if err := Write(path, Mode{Retry: 60}); err != nil {
		t.Fatal(err)
	}
	if mode, _ := Current(path); mode == nil || mode.Retry != 60 {
		t.Fatalf("Current = %+v after Write, want retry 60", mode)
	}

	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if mode, _ := Current(path); mode != nil {
		t.Fatalf("Current = %+v after Remove, want nil", mode)
	}
}

func TestCurrentSeesAnotherProcessesDownWithinARecheck(t *testing.T) {
	path := Path(t.TempDir())
	Current(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"except":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if mode, _ := Current(path); mode != nil {
		t.Fatalf("Current = %+v right after another process's down, want the last read", mode)
	}
	last, _ := reads.Load(path)
	last.(*read).at = time.Now().Add(-recheck)
	if mode, _ := Current(path); mode == nil {
		t.Fatal("Current = nil a recheck after another process's down, want down")
	}
}
