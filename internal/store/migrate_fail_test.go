package store

import (
	"context"
	"testing"
	"testing/fstest"
)

// A migration that fails must still be pending afterwards, so the next
// start runs it again instead of serving on the old schema.
func TestAFailedMigrationStaysPending(t *testing.T) {
	s := openTest(t, testConfig(t))
	ctx := context.Background()
	old := migrationSource
	t.Cleanup(func() { migrationSource = old })
	migrationSource = fstest.MapFS{
		"migrations/20990101000001_broken.tx.up.sql":   {Data: []byte("SELECT 1/0;")},
		"migrations/20990101000001_broken.tx.down.sql": {Data: []byte("SELECT 1;")},
	}
	if _, err := s.MigrateUp(ctx); err == nil {
		t.Fatal("MigrateUp succeeded with a failing migration")
	}
	applied, pending, err := s.MigrationStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 || len(pending) != 1 {
		t.Fatalf("applied %v, pending %v; want the broken one still pending", applied, pending)
	}
}
