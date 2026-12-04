package maintenance

import (
	"errors"
	"os"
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

func TestConcurrentReadsWritesAndRemovalsStayConsistent(t *testing.T) {
	path := Path(t.TempDir())
	if err := Write(path, Mode{Retry: 1, Refresh: 2}); err != nil {
		t.Fatalf("seed Write: %v", err)
	}

	start := make(chan struct{})
	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			<-start
			for range 40 {
				mode, err := Read(path)
				if err != nil {
					t.Errorf("Read: %v", err)
					return
				}
				if mode != nil && (mode.Retry < 1 || mode.Retry > 4 || mode.Refresh != 2*mode.Retry) {
					t.Errorf("Read = %+v; want complete mode", mode)
					return
				}
			}
		})
	}

	for i := 1; i <= 4; i++ {
		wg.Go(func() {
			<-start
			for range 20 {
				if err := Write(path, Mode{Retry: i, Refresh: 2 * i}); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		})
	}

	for range 2 {
		wg.Go(func() {
			<-start
			for range 20 {
				if err := Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("Remove: %v", err)
					return
				}
			}
		})
	}

	close(start)
	wg.Wait()

	if err := Write(path, Mode{Retry: 3, Refresh: 6}); err != nil {
		t.Fatalf("final Write: %v", err)
	}
	if mode, err := Read(path); err != nil || mode == nil || mode.Retry != 3 || mode.Refresh != 6 {
		t.Fatalf("Read after Write = %+v, %v; want Retry=3, Refresh=6", mode, err)
	}
	if err := Remove(path); err != nil {
		t.Fatalf("final Remove: %v", err)
	}
	if mode, err := Read(path); err != nil || mode != nil {
		t.Fatalf("Read after Remove = %+v, %v; want nil, nil", mode, err)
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
