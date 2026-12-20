package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/johnbuluba/stonksnitch/internal/config"
	"github.com/johnbuluba/stonksnitch/internal/logging"
	"github.com/johnbuluba/stonksnitch/internal/source"
	"github.com/johnbuluba/stonksnitch/internal/store"
)

// fakeDB is an in-memory engine.DB.
type fakeDB struct {
	mu       sync.Mutex
	runs     []*store.Run
	docs     map[string]map[string]bool // connection -> content -> stored
	closed   []string
	finished []finish
	// failFinish makes the next n FinishRun calls fail.
	failFinish int
	locked     map[string]bool
}

type finish struct {
	id             int64
	ok             bool
	docsNew, seen  int
	class, errText string
}

func newFakeDB() *fakeDB { return &fakeDB{docs: map[string]map[string]bool{}} }

func (d *fakeDB) StartRun(_ context.Context, conn, fp string) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := &store.Run{ID: int64(len(d.runs) + 1), Connection: conn, StartedAt: time.Now().UTC(), Fingerprint: fp}
	d.runs = append(d.runs, r)
	return r.ID, nil
}

func (d *fakeDB) LockConnection(_ context.Context, name string) (func(), bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.locked[name] {
		return nil, false, nil
	}
	if d.locked == nil {
		d.locked = map[string]bool{}
	}
	d.locked[name] = true
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.locked, name)
	}, true, nil
}

func (d *fakeDB) FinishRun(_ context.Context, id int64, ok bool, docsNew, docsSeen int, class, errText string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failFinish > 0 {
		d.failFinish--
		return errors.New("database refused the statement")
	}
	d.finished = append(d.finished, finish{id, ok, docsNew, docsSeen, class, errText})
	r := d.runs[id-1]
	now := time.Now().UTC()
	r.EndedAt, r.OK, r.DocumentsNew, r.DocumentsSeen, r.ErrorClass, r.Error = &now, &ok, docsNew, docsSeen, class, errText
	return nil
}

func (d *fakeDB) CloseOpenRuns(_ context.Context, errText string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = append(d.closed, errText)
	n := 0
	for _, r := range d.runs {
		if r.EndedAt == nil {
			now, no := time.Now().UTC(), false
			r.EndedAt, r.OK, r.ErrorClass, r.Error = &now, &no, "internal", errText
			n++
		}
	}
	return n, nil
}

func (d *fakeDB) LastRun(_ context.Context, conn string) (*store.Run, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.runs) - 1; i >= 0; i-- {
		if d.runs[i].Connection == conn {
			c := *d.runs[i]
			return &c, nil
		}
	}
	return nil, nil
}

func (d *fakeDB) LastFinishedRun(_ context.Context, conn string) (*store.Run, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.runs) - 1; i >= 0; i-- {
		if d.runs[i].Connection == conn && d.runs[i].OK != nil {
			c := *d.runs[i]
			return &c, nil
		}
	}
	return nil, nil
}

func (d *fakeDB) LastOK(_ context.Context, conn string) (*time.Time, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.runs) - 1; i >= 0; i-- {
		if r := d.runs[i]; r.Connection == conn && r.OK != nil && *r.OK {
			t := r.StartedAt
			return &t, nil
		}
	}
	return nil, nil
}

func (d *fakeDB) AddRaw(_ context.Context, _ int64, doc store.RawDocument) (int64, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.docs[doc.Connection] == nil {
		d.docs[doc.Connection] = map[string]bool{}
	}
	key := doc.Endpoint + "|" + string(doc.Content)
	isNew := !d.docs[doc.Connection][key]
	d.docs[doc.Connection][key] = true
	return 1, isNew, nil
}

func (d *fakeDB) EarliestRaw(context.Context, string, string) (*time.Time, error) { return nil, nil }

func (d *fakeDB) HasRaw(context.Context, string, string, time.Time, time.Time) (bool, error) {
	return false, nil
}

func (d *fakeDB) RawCount(_ context.Context, conn string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.docs[conn]), nil
}

func (d *fakeDB) ConsecutiveFailures(_ context.Context, conn string) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for i := len(d.runs) - 1; i >= 0; i-- {
		r := d.runs[i]
		if r.Connection != conn || r.OK == nil {
			continue
		}
		if *r.OK {
			break
		}
		n++
	}
	return n, nil
}

// addRun records a finished run that started `ago` before now.
func (d *fakeDB) addRun(conn string, now time.Time, ago time.Duration, ok bool, class string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	started, ended := now.Add(-ago), now.Add(-ago+time.Second)
	d.runs = append(d.runs, &store.Run{ID: int64(len(d.runs) + 1), Connection: conn, StartedAt: started, EndedAt: &ended, OK: &ok, ErrorClass: class})
}

// The fake source: what Collect does is looked up by connection name.
const fakeKind = "engine-test"

var (
	collectMu sync.Mutex
	collects  = map[string]func(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error{}
)

type fakeSource struct{}

func (fakeSource) Kind() string { return fakeKind }
func (fakeSource) Name() string { return "Engine Test Broker" }
func (fakeSource) Schema() source.Schema {
	return source.Schema{Secrets: []source.Field{{Name: "token", Required: true}}}
}
func (fakeSource) Collect(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error {
	collectMu.Lock()
	fn := collects[conn.Name]
	collectMu.Unlock()
	if fn == nil {
		return nil
	}
	return fn(ctx, conn, since, st)
}

func init() { source.Register(fakeSource{}) }

func onCollect(t *testing.T, name string, fn func(ctx context.Context, conn source.Connection, since time.Time, st source.RawStore) error) {
	t.Helper()
	collectMu.Lock()
	collects[name] = fn
	collectMu.Unlock()
	t.Cleanup(func() {
		collectMu.Lock()
		delete(collects, name)
		collectMu.Unlock()
	})
}

func conn(name string) config.Connection {
	return config.Connection{Name: name, Kind: fakeKind, Interval: 6 * time.Hour,
		Settings: map[string]string{}, Secrets: map[string]string{"token": "supersecrettoken"}}
}

type harness struct {
	db  *fakeDB
	eng *Engine
	log *bytes.Buffer
}

func newHarness(t *testing.T, conns ...config.Connection) *harness {
	t.Helper()
	h := &harness{db: newFakeDB(), log: &bytes.Buffer{}}
	logger := logging.New(config.LogConfig{Level: "debug", Format: "text"}, &syncWriter{w: h.log}, []string{"supersecrettoken"})
	h.eng = New(h.db, conns, logging.NewRedactor("supersecrettoken"), logger)
	return h
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

var bg = context.Background()

func TestSyncRecordsRun(t *testing.T) {
	h := newHarness(t, conn("a"))
	onCollect(t, "a", func(ctx context.Context, _ source.Connection, _ time.Time, st source.RawStore) error {
		for _, body := range []string{"one", "two", "one"} {
			if _, err := st.Add(ctx, source.RawDocument{Endpoint: "e", Content: []byte(body)}); err != nil {
				return err
			}
		}
		return nil
	})
	if err := h.eng.Sync(bg, "a"); err != nil {
		t.Fatal(err)
	}
	if len(h.db.finished) != 1 {
		t.Fatalf("%d runs finished", len(h.db.finished))
	}
	f := h.db.finished[0]
	if !f.ok || f.docsNew != 2 || f.seen != 3 || f.class != "" || f.errText != "" {
		t.Errorf("finish %+v", f)
	}
}

func TestSyncPassesLastOKAsSince(t *testing.T) {
	h := newHarness(t, conn("a"))
	var sinces []time.Time
	onCollect(t, "a", func(_ context.Context, _ source.Connection, since time.Time, _ source.RawStore) error {
		sinces = append(sinces, since)
		return nil
	})
	_ = h.eng.Sync(bg, "a")
	_ = h.eng.Sync(bg, "a")
	if len(sinces) != 2 || !sinces[0].IsZero() {
		t.Fatalf("sinces %v", sinces)
	}
	first := h.db.runs[0].StartedAt
	if !sinces[1].Equal(first) {
		t.Errorf("second since %v, want the first run's start %v", sinces[1], first)
	}
}

func TestSyncPassesConnectionWithoutEngineSettings(t *testing.T) {
	c := conn("a")
	c.Settings["key_expires_on"] = "2027-01-31"
	h := newHarness(t, c)
	var got source.Connection
	onCollect(t, "a", func(_ context.Context, sc source.Connection, _ time.Time, _ source.RawStore) error {
		got = sc
		return nil
	})
	if err := h.eng.Sync(bg, "a"); err != nil {
		t.Fatal(err)
	}
	if got.Name != "a" || got.Kind != fakeKind || got.Secrets["token"] != "supersecrettoken" {
		t.Errorf("connection %+v", got)
	}
	if _, has := got.Settings["key_expires_on"]; has {
		t.Error("the source received key_expires_on")
	}
}

func TestSyncLogLinesCarryRunContext(t *testing.T) {
	h := newHarness(t, conn("a"))
	onCollect(t, "a", func(ctx context.Context, _ source.Connection, _ time.Time, _ source.RawStore) error {
		logging.From(ctx).Info("from the source")
		return nil
	})
	_ = h.eng.Sync(bg, "a")
	for _, msg := range []string{`msg="from the source"`, `msg="sync started"`, `msg="sync finished"`} {
		line := ""
		for _, l := range strings.Split(h.log.String(), "\n") {
			if strings.Contains(l, msg) {
				line = l
			}
		}
		for _, attr := range []string{"connection=a", "kind=" + fakeKind, "run_id=1"} {
			if !strings.Contains(line, attr) {
				t.Errorf("%s line lacks %s: %q", msg, attr, line)
			}
		}
	}
}

func TestSyncFailureIsRedactedAndClassified(t *testing.T) {
	h := newHarness(t, conn("a"))
	var hooked []string
	h.eng.SetHooks(Hooks{RunFinished: func(conn, kind string, ok bool, class string, _ time.Duration, _ int) {
		hooked = append(hooked, fmt.Sprintf("%s %s %v %s", conn, kind, ok, class))
	}})
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		return source.Classify(source.ClassAuth, errors.New("GET https://x/?t=supersecrettoken failed"))
	})
	err := h.eng.Sync(bg, "a")
	if err == nil || strings.Contains(err.Error(), "supersecrettoken") {
		t.Fatalf("err = %v", err)
	}
	f := h.db.finished[0]
	if f.ok || f.class != "auth" || !strings.Contains(f.errText, "***") || strings.Contains(f.errText, "supersecrettoken") {
		t.Errorf("finish %+v", f)
	}
	if strings.Contains(h.log.String(), "supersecrettoken") || !strings.Contains(h.log.String(), "level=ERROR") {
		t.Errorf("log: %s", h.log.String())
	}
	if len(hooked) != 1 || hooked[0] != "a "+fakeKind+" false auth" {
		t.Errorf("hook %v", hooked)
	}
	sts, _ := h.eng.Statuses(bg)
	if sts[0].ErrorClass != "auth" || sts[0].ConsecutiveFailures != 1 {
		t.Errorf("status %+v", sts[0])
	}
}

func TestSyncRecoversPanic(t *testing.T) {
	h := newHarness(t, conn("a"))
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		panic("boom")
	})
	if err := h.eng.Sync(bg, "a"); err == nil {
		t.Fatal("no error")
	}
	f := h.db.finished[0]
	if f.ok || f.class != "internal" || !strings.Contains(f.errText, "panic") {
		t.Errorf("finish %+v", f)
	}
	// The connection is usable again.
	onCollect(t, "a", nil)
	if err := h.eng.Sync(bg, "a"); err != nil {
		t.Errorf("sync after a panic: %v", err)
	}
}

func TestNoOverlap(t *testing.T) {
	h := newHarness(t, conn("a"), conn("b"))
	entered, release := make(chan struct{}), make(chan struct{})
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		close(entered)
		<-release
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- h.eng.Sync(bg, "a") }()
	<-entered
	if err := h.eng.Sync(bg, "a"); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("second sync of a: %v", err)
	}
	sts, _ := h.eng.Statuses(bg)
	if !sts[0].Running || sts[1].Running {
		t.Errorf("running flags: a=%v b=%v", sts[0].Running, sts[1].Running)
	}
	if err := h.eng.Sync(bg, "b"); err != nil {
		t.Errorf("sync of b while a runs: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("first sync: %v", err)
	}
	if err := h.eng.Sync(bg, "nope"); !errors.Is(err, ErrUnknownConnection) {
		t.Errorf("unknown connection: %v", err)
	}
}

func TestProblemConnectionsAreSkipped(t *testing.T) {
	notConfigured := conn("pending")
	notConfigured.Secrets = map[string]string{}
	notConfigured.Problem = "secret token: environment variable X is not set"
	unknownKind := conn("mystery")
	unknownKind.Kind = "no-such-broker"
	invalid := conn("invalid")
	invalid.Settings["typo"] = "x"
	h := newHarness(t, notConfigured, unknownKind, invalid, conn("good"))

	sts, err := h.eng.Statuses(bg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"secret token: environment variable X is not set", "unknown kind no-such-broker", "unknown setting typo", ""}
	for i, st := range sts {
		if st.Problem != want[i] {
			t.Errorf("%s: problem %q, want %q", st.Name, st.Problem, want[i])
		}
		if (st.NextDue == nil) != (want[i] != "") {
			t.Errorf("%s: NextDue %v", st.Name, st.NextDue)
		}
	}
	if sts[3].KindName != "Engine Test Broker" {
		t.Errorf("kind name %q", sts[3].KindName)
	}
	if err := h.eng.Sync(bg, "pending"); err == nil || !strings.Contains(err.Error(), "is not set") {
		t.Errorf("sync of a problem connection: %v", err)
	}
	if n := strings.Count(h.log.String(), "level=WARN"); n != 3 {
		t.Errorf("%d warnings for 3 unusable connections: %s", n, h.log.String())
	}

	ran := make(chan string, 8)
	for _, name := range []string{"pending", "mystery", "invalid", "good"} {
		onCollect(t, name, func(_ context.Context, c source.Connection, _ time.Time, _ source.RawStore) error {
			ran <- c.Name
			return nil
		})
	}
	h.runSchedulerOnce(t)
	close(ran)
	var names []string
	for n := range ran {
		names = append(names, n)
	}
	if fmt.Sprint(names) != "[good]" {
		t.Errorf("scheduler ran %v, want only good", names)
	}
}

func TestKeyExpiresOn(t *testing.T) {
	good, bad := conn("good"), conn("bad")
	good.Settings["key_expires_on"] = "2027-01-31"
	bad.Settings["key_expires_on"] = "soon"
	h := newHarness(t, good, bad)
	sts, _ := h.eng.Statuses(bg)
	if sts[0].KeyExpiresOn == nil || sts[0].KeyExpiresOn.Format(time.DateOnly) != "2027-01-31" || sts[0].Problem != "" {
		t.Errorf("good: %+v", sts[0])
	}
	if sts[1].Problem == "" || !strings.Contains(sts[1].Problem, "key_expires_on") {
		t.Errorf("bad: problem %q", sts[1].Problem)
	}
}

func TestStartClosesOpenRuns(t *testing.T) {
	h := newHarness(t, conn("a"))
	_, _ = h.db.StartRun(bg, "a", "")
	h.runSchedulerOnce(t)
	if len(h.db.closed) != 1 || h.db.closed[0] != "interrupted by a restart" {
		t.Errorf("CloseOpenRuns calls: %v", h.db.closed)
	}
	if r := h.db.runs[0]; r.OK == nil || *r.OK {
		t.Errorf("open run not closed as failed: %+v", r)
	}
}

func TestSyncSurvivesCancelledContextWhenRecording(t *testing.T) {
	h := newHarness(t, conn("a"))
	ctx, cancel := context.WithCancel(bg)
	onCollect(t, "a", func(ctx context.Context, _ source.Connection, _ time.Time, _ source.RawStore) error {
		cancel()
		return ctx.Err()
	})
	_ = h.eng.Sync(ctx, "a")
	if len(h.db.finished) != 1 || h.db.finished[0].ok || h.db.finished[0].class != "unavailable" {
		t.Errorf("finish %+v", h.db.finished)
	}
}

// Another process holding the connection's lock means a sync is running.
func TestSyncRespectsTheDatabaseLock(t *testing.T) {
	h := newHarness(t, conn("a"))
	unlock, _, _ := h.db.LockConnection(bg, "a")
	if err := h.eng.Sync(bg, "a"); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("sync while another process holds the lock: %v", err)
	}
	if len(h.db.runs) != 0 {
		t.Error("a run was started")
	}
	unlock()
	if err := h.eng.Sync(bg, "a"); err != nil {
		t.Errorf("sync after the lock was released: %v", err)
	}
	if h.db.locked["a"] {
		t.Error("the engine did not release the lock")
	}
}

// Broker error text is raw bytes; what is stored must be storable.
func TestErrorTextIsMadeStorable(t *testing.T) {
	h := newHarness(t, conn("a"))
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		return errors.New("bad \x00 byte, bad utf8 \xff, a tab\tand " + strings.Repeat("long ", 2000))
	})
	_ = h.eng.Sync(bg, "a")
	text := h.db.finished[0].errText
	if strings.ContainsAny(text, "\x00\t") || !utf8.ValidString(text) || len([]rune(text)) > 2100 {
		t.Errorf("stored error text is not clean (%d runes): %.60q", len([]rune(text)), text)
	}
	if !strings.HasPrefix(text, "bad ") {
		t.Errorf("text %.40q", text)
	}
}

func TestFinishRunIsRetriedOnce(t *testing.T) {
	h := newHarness(t, conn("a"))
	h.db.failFinish = 1
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		return source.Classify(source.ClassAuth, errors.New("token expired"))
	})
	_ = h.eng.Sync(bg, "a")
	if len(h.db.finished) != 1 || h.db.finished[0].ok || h.db.finished[0].class != "auth" {
		t.Errorf("the run was not recorded on the second try: %+v", h.db.finished)
	}
}

// A run that never got its end recorded must not read as healthy.
func TestOpenRunThatIsNotRunningCountsAsFailed(t *testing.T) {
	now := time.Now().UTC()
	h := newHarness(t, conn("a"))
	h.eng.now = func() time.Time { return now }
	h.db.addRun("a", now, 3*time.Hour, true, "")
	h.db.runs = append(h.db.runs, &store.Run{ID: 2, Connection: "a", StartedAt: now.Add(-40 * time.Minute)})
	sts, err := h.eng.Statuses(bg)
	if err != nil {
		t.Fatal(err)
	}
	if sts[0].ErrorClass != "internal" {
		t.Errorf("error class %q, want internal", sts[0].ErrorClass)
	}
	if sts[0].NextDue.After(now) {
		t.Errorf("not retried after 30 minutes: next due %v", sts[0].NextDue)
	}
}

// Syncs started through the API are waited for at shutdown like the
// scheduler's.
func TestBackgroundSyncsAreWaitedFor(t *testing.T) {
	h := newHarness(t, conn("a"))
	ctx, cancel := context.WithCancel(bg)
	entered := make(chan struct{})
	onCollect(t, "a", func(ctx context.Context, _ source.Connection, _ time.Time, _ source.RawStore) error {
		close(entered)
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond)
		return ctx.Err()
	})
	h.eng.SyncInBackground(ctx, "a")
	<-entered
	if h.eng.Wait(20 * time.Millisecond) {
		t.Error("Wait returned true while a sync was running")
	}
	cancel()
	if !h.eng.Wait(5 * time.Second) {
		t.Fatal("Wait did not see the sync end")
	}
	if len(h.db.finished) != 1 || h.db.finished[0].class != "unavailable" {
		t.Errorf("the interrupted run was not recorded: %+v", h.db.finished)
	}
}

// During a retry a failing connection must keep reading as failing.
func TestFailureClassIsKeptWhileARetryRuns(t *testing.T) {
	h := newHarness(t, conn("a"))
	h.db.addRun("a", time.Now().UTC(), time.Hour, false, "auth")
	entered, release := make(chan struct{}), make(chan struct{})
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error {
		close(entered)
		<-release
		return nil
	})
	h.eng.SyncInBackground(bg, "a")
	<-entered
	sts, err := h.eng.Statuses(bg)
	if err != nil || !sts[0].Running || sts[0].ErrorClass != "auth" {
		t.Errorf("while retrying: running %v, class %q, %v", sts[0].Running, sts[0].ErrorClass, err)
	}
	close(release)
	h.eng.Wait(5 * time.Second)
	if sts, _ := h.eng.Statuses(bg); sts[0].ErrorClass != "" {
		t.Errorf("after a good run: class %q", sts[0].ErrorClass)
	}
}

// The fake broker accepts files that begin with "statement".
func (fakeSource) Import(filename string, content []byte) (source.RawDocument, error) {
	if !strings.HasPrefix(string(content), "statement") {
		return source.RawDocument{}, source.Classify(source.ClassBadResponse, errors.New("not a statement of this broker"))
	}
	return source.RawDocument{Endpoint: "statement", Content: content, Meta: map[string]string{"filename": filename}}, nil
}

func TestImportStoresAFileAndHasItRead(t *testing.T) {
	// The connection has no key yet: a file can be read all the same.
	broken := conn("b")
	broken.Problem = "secret token is not set"
	h := newHarness(t, conn("a"), broken)
	read := make(chan string, 2)
	h.eng.SetHooks(Hooks{Imported: func(name string) { read <- name }})
	for _, name := range []string{"a", "b"} {
		id, isNew, err := h.eng.Import(context.Background(), name, "s.xlsx", []byte("statement 1"))
		if err != nil || !isNew || id == 0 {
			t.Fatalf("%s: id %d, new %v, %v", name, id, isNew, err)
		}
		if got := <-read; got != name {
			t.Errorf("read after the import of %s: %s", name, got)
		}
	}
	if _, again, err := h.eng.Import(context.Background(), "a", "s.xlsx", []byte("statement 1")); err != nil || again {
		t.Errorf("the same file again: new %v, %v", again, err)
	}
	<-read
	if len(h.db.finished) != 0 {
		t.Errorf("an import was recorded as a sync: %+v", h.db.finished)
	}
	if _, _, err := h.eng.Import(context.Background(), "nobody", "s.xlsx", []byte("statement")); !errors.Is(err, ErrUnknownConnection) {
		t.Errorf("unknown connection: %v", err)
	}
	if _, _, err := h.eng.Import(context.Background(), "a", "s.xlsx", []byte("holiday photos")); source.ClassOf(err) != source.ClassBadResponse {
		t.Errorf("another file: %v", err)
	}
	if !h.eng.Wait(time.Second) {
		t.Error("the engine does not come to rest after imports")
	}
}

// What follows a sync (reading what it stored) runs once the sync has let
// go of its lock and its claim: holding them would pin a database
// connection each and keep the connection showing as syncing.
func TestWhatFollowsASyncRunsOutsideItsLock(t *testing.T) {
	h := newHarness(t, conn("a"))
	onCollect(t, "a", func(context.Context, source.Connection, time.Time, source.RawStore) error { return nil })
	var lockedAfter, claimedAfter bool
	h.eng.SetHooks(Hooks{RunFinished: func(name, _ string, _ bool, _ string, _ time.Duration, _ int) {
		h.db.mu.Lock()
		lockedAfter = h.db.locked[name]
		h.db.mu.Unlock()
		c := h.eng.byName[name]
		claimedAfter = !c.claim()
		if !claimedAfter {
			c.release()
		}
	}})
	if err := h.eng.Sync(bg, "a"); err != nil {
		t.Fatal(err)
	}
	h.eng.SyncInBackground(bg, "a")
	h.eng.Wait(5 * time.Second)
	if lockedAfter || claimedAfter {
		t.Errorf("after the sync: still locked %v, still claimed %v", lockedAfter, claimedAfter)
	}
}

// Each running sync holds a database connection for its lock: only so
// many run at once, the rest wait their turn.
func TestOnlySoManySyncsRunAtOnce(t *testing.T) {
	names := []string{"a", "b", "c", "d"}
	var cs []config.Connection
	for _, n := range names {
		cs = append(cs, conn(n))
	}
	h := newHarness(t, cs...)
	h.eng.SetConcurrency(2)
	var mu sync.Mutex
	running, most := 0, 0
	for _, n := range names {
		onCollect(t, n, func(context.Context, source.Connection, time.Time, source.RawStore) error {
			mu.Lock()
			running++
			most = max(most, running)
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			running--
			mu.Unlock()
			return nil
		})
	}
	for _, n := range names {
		h.eng.SyncInBackground(bg, n)
	}
	if !h.eng.Wait(5 * time.Second) {
		t.Fatal("the syncs did not end")
	}
	if most != 2 || len(h.db.finished) != 4 {
		t.Errorf("at most %d at once, %d finished; want 2 and 4", most, len(h.db.finished))
	}
}
