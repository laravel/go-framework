package queue

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// testDriver is a Driver used to exercise connection validation.
type testDriver struct{}

func (*testDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (*testDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (*testDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

// funcDriver is a Driver whose values are functions, so a nil one is only
// caught by inspecting its kind.
type funcDriver func()

func (funcDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (funcDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (funcDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

// mapDriver, sliceDriver, and chanDriver are Drivers whose values are maps,
// slices, and channels, which can also be nil behind a non-nil interface.
type mapDriver map[string]bool

func (mapDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (mapDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (mapDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

type sliceDriver []string

func (sliceDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (sliceDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (sliceDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

type chanDriver chan struct{}

func (chanDriver) Push(context.Context, string, []byte, time.Duration) error { return nil }

func (chanDriver) Reserve(context.Context, []string) (Reserved, error) { return nil, nil }

func (chanDriver) Clear(context.Context, string) (int64, error) { return 0, nil }

func TestNewRejectsAConnectionWhoseDriverCannotRun(t *testing.T) {
	var (
		nilPointer *testDriver
		nilFunc    funcDriver
		nilMap     mapDriver
		nilSlice   sliceDriver
		nilChan    chanDriver
	)

	tests := []struct {
		name   string
		driver Driver
		want   string
	}{
		{name: "nil driver", driver: nil, want: `the "sync" queue connection has no driver`},
		{name: "nil pointer driver", driver: nilPointer, want: `the "sync" queue connection's driver is a nil *queue.testDriver`},
		{name: "nil function driver", driver: nilFunc, want: `the "sync" queue connection's driver is a nil queue.funcDriver`},
		{name: "nil map driver", driver: nilMap, want: `the "sync" queue connection's driver is a nil queue.mapDriver`},
		{name: "nil slice driver", driver: nilSlice, want: `the "sync" queue connection's driver is a nil queue.sliceDriver`},
		{name: "nil channel driver", driver: nilChan, want: `the "sync" queue connection's driver is a nil queue.chanDriver`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(Config{
				Default:     "sync",
				Connections: map[string]Connection{"sync": {Driver: tt.driver}},
			})
			if err == nil {
				t.Fatalf("New accepted %s", tt.name)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("New returned %q, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestNewChecksEveryConnectionsDriver(t *testing.T) {
	_, err := New(Config{
		Default: "sync",
		Connections: map[string]Connection{
			"sync":  {Driver: SyncDriver},
			"empty": {},
		},
	})
	if err == nil {
		t.Fatal("New accepted a connection without a driver")
	}
	if !strings.Contains(err.Error(), `the "empty" queue connection has no driver`) {
		t.Errorf("New returned %q, want it to name the empty connection", err)
	}
}

func TestNewAcceptsTheSentinelAndUnavailableDrivers(t *testing.T) {
	drivers := map[string]Driver{
		"sync":        SyncDriver,
		"discard":     DiscardDriver,
		"unavailable": Unavailable(errors.New("the backend is down")),
	}
	for name, driver := range drivers {
		t.Run(name, func(t *testing.T) {
			q, err := New(Config{
				Default:     name,
				Connections: map[string]Connection{name: {Driver: driver}},
			})
			if err != nil {
				t.Fatalf("New rejected the %s driver: %v", name, err)
			}
			if q == nil {
				t.Fatal("New returned a nil Queue")
			}
		})
	}
}
