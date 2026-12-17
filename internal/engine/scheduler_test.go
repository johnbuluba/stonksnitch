package engine

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/source"
)

// runSchedulerOnce starts the scheduler, lets it make its first pass and
// the syncs that pass started, and stops it.
func (h *harness) runSchedulerOnce(t *testing.T) {
	t.Helper()
	ticks := make(chan time.Time)
	h.eng.ticks = ticks
	ctx, cancel := context.WithCancel(bg)
	done := make(chan error, 1)
	go func() { done <- h.eng.Start(ctx) }()
	// The first pass happens before the first tick is read; a tick that is
	// accepted therefore means that pass, and its syncs, were started.
	ticks <- time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestDueTimes(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		ago   time.Duration
		ok    bool
		class string
		never bool
		due   bool
	}{
		{name: "never run", never: true, due: true},
		{name: "ok 2h ago", ago: 2 * time.Hour, ok: true, due: false},
		{name: "ok 6h01m ago", ago: 6*time.Hour + time.Minute, ok: true, due: true},
		{name: "unavailable 31m ago", ago: 31 * time.Minute, class: "unavailable", due: true},
		{name: "unavailable 10m ago", ago: 10 * time.Minute, class: "unavailable", due: false},
		{name: "rate limited 31m ago", ago: 31 * time.Minute, class: "rate_limited", due: true},
		{name: "auth 31m ago", ago: 31 * time.Minute, class: "auth", due: false},
		{name: "auth 6h01m ago", ago: 6*time.Hour + time.Minute, class: "auth", due: true},
		{name: "config 31m ago", ago: 31 * time.Minute, class: "config", due: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, conn("a"))
			h.eng.now = func() time.Time { return now }
			if !tc.never {
				h.db.addRun("a", now, tc.ago, tc.ok, tc.class)
			}
			sts, err := h.eng.Statuses(bg)
			if err != nil {
				t.Fatal(err)
			}
			if sts[0].NextDue == nil {
				t.Fatal("no NextDue")
			}
			if got := !sts[0].NextDue.After(now); got != tc.due {
				t.Errorf("due = %v (next due %v), want %v", got, sts[0].NextDue, tc.due)
			}
		})
	}
}

// A refused key is not retried every quarter of an hour.
func TestRefusedKeyWaitsEvenOnAShortInterval(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	c := conn("a")
	c.Interval = 15 * time.Minute
	h := newHarness(t, c)
	h.eng.now = func() time.Time { return now }
	h.db.addRun("a", now, time.Hour, false, "auth")
	sts, _ := h.eng.Statuses(bg)
	if !sts[0].NextDue.After(now.Add(4 * time.Hour)) {
		t.Errorf("next try at %v, want about six hours after the failure", sts[0].NextDue)
	}
}

func TestShortIntervalCapsFailureRetry(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	c := conn("a")
	c.Interval = 15 * time.Minute
	h := newHarness(t, c)
	h.eng.now = func() time.Time { return now }
	h.db.addRun("a", now, 16*time.Minute, false, "unavailable")
	sts, _ := h.eng.Statuses(bg)
	if sts[0].NextDue.After(now) {
		t.Errorf("not due after the interval: %v", sts[0].NextDue)
	}
}

func TestSchedulerRunsDueConnectionsAndTicks(t *testing.T) {
	h := newHarness(t, conn("due"), conn("fresh"))
	h.db.addRun("fresh", time.Now().UTC(), time.Minute, true, "")
	var mu sync.Mutex
	var ran []string
	for _, name := range []string{"due", "fresh"} {
		onCollect(t, name, func(_ context.Context, c source.Connection, _ time.Time, _ source.RawStore) error {
			mu.Lock()
			ran = append(ran, c.Name)
			mu.Unlock()
			return nil
		})
	}
	ticked := 0
	h.eng.SetHooks(Hooks{Tick: func(time.Time) { mu.Lock(); ticked++; mu.Unlock() }})
	h.runSchedulerOnce(t)
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 1 || ran[0] != "due" {
		t.Errorf("ran %v, want [due]", ran)
	}
	if ticked < 1 {
		t.Error("Tick hook not called")
	}
}

// Two scheduler passes in quick succession start one sync, not two.
func TestBackgroundSyncIsClaimedAtOnce(t *testing.T) {
	h := newHarness(t, conn("a"))
	release := make(chan struct{})
	var mu sync.Mutex
	started := 0
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		mu.Lock()
		started++
		mu.Unlock()
		<-release
		return nil
	})
	h.eng.SyncInBackground(bg, "a")
	h.eng.SyncInBackground(bg, "a")
	sts, _ := h.eng.Statuses(bg)
	if !sts[0].Running {
		t.Error("not marked running as soon as it was asked for")
	}
	close(release)
	if !h.eng.Wait(5 * time.Second) {
		t.Fatal("sync did not end")
	}
	if started != 1 {
		t.Errorf("%d syncs started, want 1", started)
	}
}
