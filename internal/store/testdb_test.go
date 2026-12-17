package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/johnbuluba/stonksnitch/internal/config"
)

// testConfig returns a database configuration pointing at a fresh schema,
// dropped when the test ends. Tests are skipped without a test database.
func testConfig(t *testing.T) config.DatabaseConfig {
	t.Helper()
	base := os.Getenv("STONKSNITCH_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("STONKSNITCH_TEST_DATABASE_URL is not set")
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	schema := "t_" + hex.EncodeToString(b)

	admin, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`)
		_ = admin.Close()
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()

	cfg := config.Default().Database
	cfg.URL = u.String()
	cfg.ConnectWait = 5 * time.Second
	return cfg
}

func openTest(t *testing.T, cfg config.DatabaseConfig) *Store {
	t.Helper()
	s, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// testStore returns a migrated store on a fresh schema.
func testStore(t *testing.T) *Store {
	t.Helper()
	s := openTest(t, testConfig(t))
	if _, err := s.MigrateUp(context.Background()); err != nil {
		t.Fatalf("MigrateUp: %v", err)
	}
	// Figures only cover configured connections: these are the names the
	// tests store data under.
	if err := s.SetConnections(context.Background(), testConnections); err != nil {
		t.Fatalf("SetConnections: %v", err)
	}
	return s
}

var testConnections = []string{"c", "a", "b", "ibkr", "etoro", "f24", "freedom24"}
