package sink

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

type fakeSink struct {
	pushes [][]Value
	fail   error
}

func (f *fakeSink) Kind() string { return "fake" }
func (f *fakeSink) Check(cfg Config) error {
	if cfg.Settings["url"] == "" {
		return errors.New("setting url: required")
	}
	return nil
}
func (f *fakeSink) Push(_ context.Context, _ Config, values []Value) (Result, error) {
	f.pushes = append(f.pushes, values)
	return Result{Written: len(values)}, f.fail
}

type fakeData struct {
	rebuilding bool
	values     []store.ConnectionValue
}

func (d *fakeData) Rebuilding(context.Context) (bool, error) { return d.rebuilding, nil }
func (d *fakeData) ConnectionValues(context.Context) ([]store.ConnectionValue, error) {
	return d.values, nil
}
func (d *fakeData) SinkHistory(_ context.Context, connection string) (store.SinkHistory, error) {
	return store.SinkHistory{Connection: connection}, nil
}

// fakeHistory is a history sink: it records what it was given.
type fakeHistory struct {
	accounts []Account
	deadline time.Duration
	data     History
}

func (f *fakeHistory) Kind() string                                          { return "fake-history" }
func (f *fakeHistory) Check(Config) error                                    { return nil }
func (f *fakeHistory) Push(context.Context, Config, []Value) (Result, error) { panic("Push called") }
func (f *fakeHistory) PushHistory(ctx context.Context, _ Config, data History, accounts []Account) (Result, error) {
	f.accounts, f.data = accounts, data
	if d, ok := ctx.Deadline(); ok {
		f.deadline = time.Until(d)
	}
	return Result{Written: 7, Unchanged: 3}, nil
}

var history = &fakeHistory{}

func init() { Register(history) }

func sp(s string) *string { return &s }

var fake = &fakeSink{}

func init() { Register(fake) }

func newRunner(t *testing.T, d *fakeData, sinks ...config.Sink) *Runner {
	t.Helper()
	fake.pushes, fake.fail = nil, nil
	return NewRunner(sinks, d, "EUR", slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func budget() config.Sink {
	return config.Sink{Name: "budget", Kind: "fake", Interval: time.Hour, Settings: map[string]string{"url": "x"},
		Accounts: []config.SinkAccount{{Connection: "etoro", To: "eToro"}, {Connection: "ibkr", To: "IBKR"}, {Connection: "gone", To: "Gone"}}}
}

func TestRunnerPushesThePricedValuesOfMappedConnections(t *testing.T) {
	d := &fakeData{values: []store.ConnectionValue{
		{Connection: "etoro", Day: "2026-01-02", ValueBase: sp("1050.00")},
		{Connection: "ibkr", Day: "2026-01-02"},                              // not priced
		{Connection: "freedom24", Day: "2026-01-02", ValueBase: sp("10.00")}, // not mapped
	}}
	r := newRunner(t, d, budget())
	r.RunDue(ctx, time.Now())
	if len(fake.pushes) != 1 || len(fake.pushes[0]) != 1 {
		t.Fatalf("pushes %+v", fake.pushes)
	}
	v := fake.pushes[0][0]
	if v.Connection != "etoro" || v.To != "eToro" || v.Day != "2026-01-02" || v.Amount.String() != "1050" {
		t.Errorf("value %+v", v)
	}
	st := r.Statuses()[0]
	if !st.OK || st.LastRun.IsZero() || !strings.Contains(st.Note, "ibkr has no priced value") || !strings.Contains(st.Note, "gone has no value") {
		t.Errorf("status %+v", st)
	}
}

func TestRunnerWaitsForItsInterval(t *testing.T) {
	d := &fakeData{values: []store.ConnectionValue{{Connection: "etoro", Day: "2026-01-02", ValueBase: sp("1.00")}}}
	r := newRunner(t, d, budget())
	now := time.Now()
	r.RunDue(ctx, now)
	r.RunDue(ctx, now.Add(59*time.Minute))
	r.RunDue(ctx, now.Add(61*time.Minute))
	if len(fake.pushes) != 2 {
		t.Errorf("%d pushes in 61 minutes at an hour's interval", len(fake.pushes))
	}
}

func TestRunnerWritesNothingWhileFiguresAreRebuilt(t *testing.T) {
	d := &fakeData{rebuilding: true, values: []store.ConnectionValue{{Connection: "etoro", Day: "2026-01-02", ValueBase: sp("1.00")}}}
	r := newRunner(t, d, budget())
	now := time.Now()
	r.RunDue(ctx, now)
	if len(fake.pushes) != 0 {
		t.Fatalf("pushed while rebuilding: %+v", fake.pushes)
	}
	// Once the figures are whole, at the next pass, not an interval later.
	d.rebuilding = false
	r.RunDue(ctx, now.Add(time.Minute))
	if len(fake.pushes) != 1 {
		t.Errorf("%d pushes after the rebuild", len(fake.pushes))
	}
}

func TestRunnerRecordsAFailure(t *testing.T) {
	d := &fakeData{values: []store.ConnectionValue{{Connection: "etoro", Day: "2026-01-02", ValueBase: sp("1.00")}}}
	r := newRunner(t, d, budget())
	fake.fail = errors.New("eToro: the account is on budget")
	r.RunDue(ctx, time.Now())
	if st := r.Statuses()[0]; st.OK || !strings.Contains(st.Error, "on budget") || !st.LastSuccess.IsZero() {
		t.Errorf("status %+v", st)
	}
}

func TestRunnerSkipsSinksThatCannotBeUsed(t *testing.T) {
	unknown := budget()
	unknown.Name, unknown.Kind = "other", "nope"
	unset := budget()
	unset.Name, unset.Problem = "unset", "secret api_key: environment variable X is not set"
	unchecked := budget()
	unchecked.Name, unchecked.Settings = "unchecked", nil
	r := newRunner(t, &fakeData{}, unknown, unset, unchecked)
	r.RunDue(ctx, time.Now())
	if len(fake.pushes) != 0 {
		t.Errorf("pushes %+v", fake.pushes)
	}
	for _, st := range r.Statuses() {
		if st.Problem == "" {
			t.Errorf("%s has no problem: %+v", st.Name, st)
		}
	}
}

var ctx = context.Background()

func TestRunnerFailsWhenNothingCanBeSent(t *testing.T) {
	d := &fakeData{values: []store.ConnectionValue{{Connection: "etoro", Day: "2026-01-02"}}}
	r := newRunner(t, d, budget())
	r.RunDue(ctx, time.Now())
	if len(fake.pushes) != 0 {
		t.Errorf("pushes %+v", fake.pushes)
	}
	if st := r.Statuses()[0]; st.OK || !strings.Contains(st.Error, "nothing to send") || !strings.Contains(st.Error, "etoro has no priced value") {
		t.Errorf("status %+v", st)
	}
}

func TestRunnerGivesAHistorySinkItsAccountsAndTheData(t *testing.T) {
	d := &fakeData{}
	cfg := config.Sink{Name: "folio", Kind: "fake-history", Interval: time.Hour,
		Accounts: []config.SinkAccount{{Connection: "etoro", To: "eToro"}, {Connection: "ibkr", To: "IBKR"}}}
	r := newRunner(t, d, cfg)
	r.RunDue(ctx, time.Now())
	if len(history.accounts) != 2 || history.accounts[0] != (Account{Connection: "etoro", To: "eToro"}) || history.data != d {
		t.Fatalf("accounts %+v data %v", history.accounts, history.data)
	}
	// A first copy of a long history takes minutes.
	if history.deadline < 20*time.Minute {
		t.Errorf("deadline %s", history.deadline)
	}
	if st := r.Statuses()[0]; !st.OK || st.Written != 7 || st.Unchanged != 3 {
		t.Errorf("status %+v", st)
	}
}

// A failed run is tried again soon, not an interval later: one brief
// failure of a sink that runs every six hours must not stay for hours.
func TestRunnerRetriesAFailureSoon(t *testing.T) {
	d := &fakeData{values: []store.ConnectionValue{{Connection: "etoro", Day: "2026-01-02", ValueBase: sp("1.00")}}}
	slow := budget()
	slow.Interval = 6 * time.Hour
	r := newRunner(t, d, slow)
	fake.fail = errors.New("connection refused")
	now := time.Now()
	r.RunDue(ctx, now)
	fake.fail = nil
	r.RunDue(ctx, now.Add(29*time.Minute))
	r.RunDue(ctx, now.Add(31*time.Minute))
	if len(fake.pushes) != 2 || !r.Statuses()[0].OK {
		t.Errorf("%d pushes, status %+v; want the failure retried after half an hour", len(fake.pushes), r.Statuses()[0])
	}
	// Once it works, it waits its interval again.
	r.RunDue(ctx, now.Add(2*time.Hour))
	if len(fake.pushes) != 2 {
		t.Errorf("%d pushes: ran again before its interval", len(fake.pushes))
	}
}
