package store

import (
	"bytes"
	"context"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/stonksnitch/internal/logging"
)

var ctx = context.Background()

func tables(t *testing.T, s *Store) map[string]bool {
	t.Helper()
	var names []string
	err := s.db.NewRaw(`SELECT table_name FROM information_schema.tables WHERE table_schema = current_schema()`).Scan(ctx, &names)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

func TestMigrateUpIsIdempotent(t *testing.T) {
	s := testStore(t)
	applied, err := s.MigrateUp(ctx)
	if err != nil || len(applied) != 0 {
		t.Fatalf("second MigrateUp = %v, %v", applied, err)
	}
	done, pending, err := s.MigrationStatus(ctx)
	if err != nil || len(done) != 8 || len(pending) != 0 {
		t.Fatalf("status = %v applied, %v pending, %v", done, pending, err)
	}
}

func TestMigrateDownThenUp(t *testing.T) {
	s := testStore(t)
	want := []string{"runs", "raw_documents", "raw_sightings"}
	rolled, err := s.MigrateDown(ctx)
	if err != nil || len(rolled) != 8 {
		t.Fatalf("MigrateDown = %v, %v", rolled, err)
	}
	have := tables(t, s)
	for _, name := range want {
		if have[name] {
			t.Errorf("%s still exists after down", name)
		}
	}
	if _, err := s.MigrateUp(ctx); err != nil {
		t.Fatal(err)
	}
	have = tables(t, s)
	for _, name := range want {
		if !have[name] {
			t.Errorf("%s missing after up", name)
		}
	}
}

func startRun(t *testing.T, s *Store, conn string) int64 {
	t.Helper()
	id, err := s.StartRun(ctx, conn, "")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func doc(conn, endpoint string, content []byte) RawDocument {
	return RawDocument{Connection: conn, Endpoint: endpoint, ContentType: "application/json", Content: content}
}

func TestAddRawDeduplicates(t *testing.T) {
	s := testStore(t)
	r1, r2 := startRun(t, s, "c"), startRun(t, s, "c")
	id1, isNew1, err := s.AddRaw(ctx, r1, doc("c", "positions", []byte(`{"a":1}`)))
	if err != nil || !isNew1 {
		t.Fatalf("first AddRaw = %d, %v, %v", id1, isNew1, err)
	}
	id2, isNew2, err := s.AddRaw(ctx, r2, doc("c", "positions", []byte(`{"a":1}`)))
	if err != nil || isNew2 || id2 != id1 {
		t.Fatalf("second AddRaw = %d, %v, %v (first id %d)", id2, isNew2, err, id1)
	}
	var sightings int
	if err := s.db.NewRaw(`SELECT count(*) FROM raw_sightings WHERE raw_id = ?`, id1).Scan(ctx, &sightings); err != nil {
		t.Fatal(err)
	}
	if sightings != 2 {
		t.Errorf("sightings = %d, want 2", sightings)
	}
	if n, err := s.RawCount(ctx, "c"); err != nil || n != 1 {
		t.Errorf("RawCount = %d, %v", n, err)
	}
}

func TestAddRawDifferentEndpointIsNew(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	id1, _, _ := s.AddRaw(ctx, r, doc("c", "positions", []byte("x")))
	id2, isNew, err := s.AddRaw(ctx, r, doc("c", "trades", []byte("x")))
	if err != nil || !isNew || id2 == id1 {
		t.Fatalf("AddRaw = %d, %v, %v", id2, isNew, err)
	}
}

func TestEarliestRaw(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	if got, err := s.EarliestRaw(ctx, "c", "flex"); err != nil || got != nil {
		t.Fatalf("nothing stored: %v, %v", got, err)
	}
	for i, from := range []time.Time{
		time.Date(2025, 12, 17, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
	} {
		to := from.AddDate(0, 0, 6)
		d := doc("c", "flex", []byte{byte('a' + i)})
		d.PeriodStart, d.PeriodEnd = &from, &to
		if _, _, err := s.AddRaw(ctx, r, d); err != nil {
			t.Fatal(err)
		}
	}
	// Another connection's and another endpoint's documents do not count.
	older := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, d := range []RawDocument{doc("other", "flex", []byte("o")), doc("c", "trades", []byte("t"))} {
		d.PeriodStart, d.PeriodEnd = &older, &older
		if _, _, err := s.AddRaw(ctx, startRun(t, s, d.Connection), d); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.EarliestRaw(ctx, "c", "flex")
	if err != nil || got == nil || !got.Equal(time.Date(2025, 12, 17, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("EarliestRaw = %v, %v; want 2025-12-17", got, err)
	}
}

func TestHasRaw(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	from := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	d := doc("c", "broker_report", []byte("x"))
	d.PeriodStart, d.PeriodEnd = &from, &to
	if _, _, err := s.AddRaw(ctx, r, d); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		conn, endpoint string
		from, to       time.Time
		want           bool
	}{
		{"c", "broker_report", from, to, true},
		{"other", "broker_report", from, to, false},
		{"c", "trades", from, to, false},
		{"c", "broker_report", from.AddDate(0, 0, 1), to, false},
		{"c", "broker_report", from, to.AddDate(0, 0, 1), false},
	}
	for _, tc := range cases {
		got, err := s.HasRaw(ctx, tc.conn, tc.endpoint, tc.from, tc.to)
		if err != nil || got != tc.want {
			t.Errorf("HasRaw(%s, %s, %s, %s) = %v, %v; want %v", tc.conn, tc.endpoint,
				tc.from.Format(time.DateOnly), tc.to.Format(time.DateOnly), got, err, tc.want)
		}
	}
}

func TestListRawOmitsContent(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	for _, body := range []string{"first", "second"} {
		if _, _, err := s.AddRaw(ctx, r, doc("c", "positions", []byte(body))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	_, _, _ = s.AddRaw(ctx, r, doc("c", "trades", []byte("t")))
	_, _, _ = s.AddRaw(ctx, r, doc("other", "positions", []byte("o")))

	all, err := s.ListRaw(ctx, "c", "", 10)
	if err != nil || len(all) != 3 {
		t.Fatalf("ListRaw(c) = %d docs, %v", len(all), err)
	}
	list, err := s.ListRaw(ctx, "c", "positions", 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListRaw(c, positions) = %d docs, %v", len(list), err)
	}
	if list[0].ID < list[1].ID {
		t.Error("not newest first")
	}
	for _, d := range list {
		if d.Content != nil {
			t.Error("ListRaw returned content")
		}
		if len(d.SHA256) != 32 || d.Endpoint != "positions" || d.Connection != "c" {
			t.Errorf("unexpected metadata %+v", d)
		}
	}
	if one, _ := s.ListRaw(ctx, "c", "", 1); len(one) != 1 {
		t.Errorf("limit 1 returned %d", len(one))
	}
}

func TestGetRawReturnsContent(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	content := []byte{'a', 0x00, 'b', 0xff}
	d := doc("c", "flex", content)
	d.ContentType = "application/xml"
	d.AccountID = "U0000000"
	d.Meta = map[string]string{"page": "2"}
	id, _, err := s.AddRaw(ctx, r, d)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRaw(ctx, id)
	if err != nil || got == nil {
		t.Fatalf("GetRaw = %v, %v", got, err)
	}
	if !bytes.Equal(got.Content, content) {
		t.Errorf("content %v, want %v", got.Content, content)
	}
	if got.ContentType != "application/xml" || got.AccountID != "U0000000" || got.Meta["page"] != "2" {
		t.Errorf("metadata %+v", got)
	}
	missing, err := s.GetRaw(ctx, id+1000)
	if err != nil || missing != nil {
		t.Errorf("GetRaw(missing) = %v, %v", missing, err)
	}
}

func TestRunLifecycle(t *testing.T) {
	s := testStore(t)
	if last, err := s.LastRun(ctx, "c"); err != nil || last != nil {
		t.Fatalf("LastRun on empty = %v, %v", last, err)
	}
	if ok, err := s.LastOK(ctx, "c"); err != nil || ok != nil {
		t.Fatalf("LastOK on empty = %v, %v", ok, err)
	}
	id := startRun(t, s, "c")
	open, err := s.LastRun(ctx, "c")
	if err != nil || open == nil || open.EndedAt != nil || open.OK != nil {
		t.Fatalf("open run = %+v, %v", open, err)
	}
	if err := s.FinishRun(ctx, id, true, 2, 3, "", ""); err != nil {
		t.Fatal(err)
	}
	done, _ := s.LastRun(ctx, "c")
	if done.EndedAt == nil || done.OK == nil || !*done.OK || done.DocumentsNew != 2 || done.DocumentsSeen != 3 {
		t.Fatalf("finished run = %+v", done)
	}
	lastOK, err := s.LastOK(ctx, "c")
	if err != nil || lastOK == nil || !lastOK.Equal(done.StartedAt) {
		t.Fatalf("LastOK = %v, %v; want %v", lastOK, err, done.StartedAt)
	}
	time.Sleep(5 * time.Millisecond)
	failed := startRun(t, s, "c")
	if err := s.FinishRun(ctx, failed, false, 0, 0, "auth", "token expired"); err != nil {
		t.Fatal(err)
	}
	after, _ := s.LastOK(ctx, "c")
	if after == nil || !after.Equal(*lastOK) {
		t.Errorf("LastOK changed after a failed run: %v", after)
	}
	last, _ := s.LastRun(ctx, "c")
	if last.ErrorClass != "auth" || last.Error != "token expired" || *last.OK {
		t.Errorf("failed run = %+v", last)
	}
}

func TestCloseOpenRuns(t *testing.T) {
	s := testStore(t)
	startRun(t, s, "a")
	startRun(t, s, "b")
	n, err := s.CloseOpenRuns(ctx, "interrupted by a restart")
	if err != nil || n != 2 {
		t.Fatalf("CloseOpenRuns = %d, %v", n, err)
	}
	for _, conn := range []string{"a", "b"} {
		r, _ := s.LastRun(ctx, conn)
		if r.OK == nil || *r.OK || r.EndedAt == nil || r.ErrorClass != "internal" || r.Error != "interrupted by a restart" {
			t.Errorf("%s: %+v", conn, r)
		}
	}
	if n, _ := s.CloseOpenRuns(ctx, "again"); n != 0 {
		t.Errorf("second CloseOpenRuns = %d", n)
	}
}

func TestConsecutiveFailures(t *testing.T) {
	s := testStore(t)
	finish := func(ok bool) {
		id := startRun(t, s, "c")
		class := ""
		if !ok {
			class = "unavailable"
		}
		if err := s.FinishRun(ctx, id, ok, 0, 0, class, ""); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) {
		t.Helper()
		if n, err := s.ConsecutiveFailures(ctx, "c"); err != nil || n != want {
			t.Errorf("ConsecutiveFailures = %d, %v; want %d", n, err, want)
		}
	}
	check(0)
	finish(true)
	finish(false)
	finish(false)
	check(2)
	finish(true)
	check(0)
}

func TestRawBytes(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	_, _, _ = s.AddRaw(ctx, r, doc("c", "a", bytes.Repeat([]byte("x"), 10)))
	_, _, _ = s.AddRaw(ctx, r, doc("c", "b", bytes.Repeat([]byte("y"), 5)))
	if n, err := s.RawBytes(ctx, "c"); err != nil || n != 15 {
		t.Errorf("RawBytes = %d, %v", n, err)
	}
	if n, err := s.RawBytes(ctx, "none"); err != nil || n != 0 {
		t.Errorf("RawBytes(none) = %d, %v", n, err)
	}
}

func TestTimesAreUTC(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	id, _, _ := s.AddRaw(ctx, r, doc("c", "a", []byte("x")))
	got, err := s.GetRaw(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.FetchedAt.Location() != time.UTC {
		t.Errorf("FetchedAt location = %v", got.FetchedAt.Location())
	}
	if time.Since(got.FetchedAt) > time.Minute || time.Since(got.FetchedAt) < -time.Minute {
		t.Errorf("FetchedAt = %v", got.FetchedAt)
	}
}

func TestQueryLog(t *testing.T) {
	logged := func(t *testing.T, slow time.Duration) string {
		cfg := testConfig(t)
		cfg.SlowQuery = slow
		s := openTest(t, cfg)
		if _, err := s.MigrateUp(ctx); err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		l := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		if _, err := s.RawCount(logging.Into(ctx, l), "argument-value"); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	t.Run("debug", func(t *testing.T) {
		out := logged(t, time.Hour)
		if !strings.Contains(out, "level=DEBUG") || !strings.Contains(out, "query=") || !strings.Contains(out, "duration=") {
			t.Errorf("no debug query line: %s", out)
		}
		if strings.Contains(out, "argument-value") {
			t.Errorf("query argument logged: %s", out)
		}
	})
	t.Run("slow", func(t *testing.T) {
		if out := logged(t, time.Nanosecond); !strings.Contains(out, "level=WARN") {
			t.Errorf("slow query not at WARN: %s", out)
		}
	})
}

// moduleFiles calls fn for every non-test Go file of the module.
func moduleFiles(t *testing.T, fn func(rel, content string)) {
	t.Helper()
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		fn(filepath.ToSlash(rel), string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestNoMutationOfRaw(t *testing.T) {
	re := regexp.MustCompile(`(?i)(update\s+raw_documents|delete\s+from\s+raw_documents)`)
	files := 0
	moduleFiles(t, func(rel, content string) {
		files++
		if re.MatchString(content) {
			t.Errorf("%s modifies raw_documents; it is append-only", rel)
		}
	})
	if files == 0 {
		t.Fatal("no Go files found")
	}
}

func TestNoDirectPgx(t *testing.T) {
	moduleFiles(t, func(rel, content string) {
		if rel != "internal/store/store.go" && strings.Contains(content, `"github.com/jackc/pgx`) {
			t.Errorf("%s imports pgx directly; go through the store", rel)
		}
	})
}

func TestSanitise(t *testing.T) {
	got := sanitise("SELECT a FROM t\n WHERE name = 'it''s secret' AND sha256 = '\\xdead' AND n = 42 AND x = 1.5 LIMIT 10")
	want := "SELECT a FROM t WHERE name = ? AND sha256 = ? AND n = ? AND x = ? LIMIT ?"
	if got != want {
		t.Errorf("sanitise = %q, want %q", got, want)
	}
}

// A statement of tens of megabytes must not be copied several times over on
// its way into the database.
func TestAddRawLargeDocumentAllocatesLittle(t *testing.T) {
	s := testStore(t)
	r := startRun(t, s, "c")
	const size = 8 << 20
	content := bytes.Repeat([]byte{0xab}, size)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	id, isNew, err := s.AddRaw(ctx, r, doc("c", "flex", content))
	runtime.ReadMemStats(&after)
	if err != nil || !isNew {
		t.Fatalf("AddRaw = %d, %v, %v", id, isNew, err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 3*size {
		t.Errorf("storing %d MiB allocated %d MiB", size>>20, allocated>>20)
	}
	got, err := s.GetRaw(ctx, id)
	if err != nil || !bytes.Equal(got.Content, content) {
		t.Errorf("content did not round-trip: %v", err)
	}
}

func TestSanitiseLongStatementIsCut(t *testing.T) {
	long := "INSERT INTO t (a, b) VALUES ('" + strings.Repeat("secret", 4000) + "', 1)"
	got := sanitise(long)
	if strings.Contains(got, "secret") || len(got) > 200 {
		t.Errorf("sanitise kept %d characters: %.80s", len(got), got)
	}
	if !strings.HasPrefix(got, "INSERT INTO t (a, b) VALUES (") {
		t.Errorf("sanitise = %.80s", got)
	}
}

// Two processes (the service, and `stonksnitch sync` run by hand) must not
// sync one connection at the same time.
func TestLockConnection(t *testing.T) {
	cfg := testConfig(t)
	a, b := openTest(t, cfg), openTest(t, cfg)
	unlock, ok, err := a.LockConnection(ctx, "ibkr")
	if err != nil || !ok {
		t.Fatalf("first lock = %v, %v", ok, err)
	}
	if _, ok, err := b.LockConnection(ctx, "ibkr"); err != nil || ok {
		t.Errorf("second lock of the same connection = %v, %v", ok, err)
	}
	other, ok, err := b.LockConnection(ctx, "etoro")
	if err != nil || !ok {
		t.Errorf("lock of another connection = %v, %v", ok, err)
	} else {
		other()
	}
	unlock()
	again, ok, err := b.LockConnection(ctx, "ibkr")
	if err != nil || !ok {
		t.Fatalf("lock after unlock = %v, %v", ok, err)
	}
	again()
}

func TestARunKeepsItsFingerprint(t *testing.T) {
	s := testStore(t)
	if _, err := s.StartRun(ctx, "c", "0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	last, err := s.LastRun(ctx, "c")
	if err != nil || last == nil || last.Fingerprint != "0123456789abcdef" {
		t.Errorf("last run %+v, %v", last, err)
	}
}
