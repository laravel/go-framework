package laravel_test

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"go.laravel.com"
	"go.laravel.com/date"
	"go.laravel.com/laraveltest"
	"go.laravel.com/schedule"
)

func TestScheduleRunOnAStoppedClockRunsTheDueTasksOnceWithoutWaiting(t *testing.T) {
	var mu sync.Mutex
	var ran []string
	record := func(name string) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			ran = append(ran, name+" at "+date.Now(ctx).UTC().Format("15:04:05"))

			return nil
		}
	}
	client := laraveltest.New(t, laravel.Options{Config: laraveltest.Config(), Schedule: func(_ context.Context, s *schedule.Schedule) {
		s.Call("heartbeat", record("heartbeat")).EveryFifteenSeconds()
		s.Call("report", record("report")).EveryMinute()
	}})

	client.TravelTo(time.Date(2026, time.November, 26, 10, 1, 0, 0, time.UTC))
	started := time.Now()
	client.Command("schedule:run").AssertSuccessful()

	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("schedule:run took %s on a stopped clock, want it to return without waiting out the minute", elapsed)
	}
	slices.Sort(ran)
	if want := []string{"heartbeat at 10:01:00", "report at 10:01:00"}; !slices.Equal(ran, want) {
		t.Errorf("schedule:run ran %q, want %q", ran, want)
	}
}
