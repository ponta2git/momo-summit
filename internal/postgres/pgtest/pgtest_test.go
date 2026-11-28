package pgtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadMigrationsOrderAndBoundaries(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	metaDir := filepath.Join(dir, "drizzle", "meta")
	if err := os.MkdirAll(metaDir, 0o750); err != nil {
		t.Fatalf("mkdir drizzle/meta: %v", err)
	}
	journal := `{"entries":[{"tag":"0001_init"},{"tag":"0002_members"}]}`
	if err := os.WriteFile(filepath.Join(metaDir, "_journal.json"), []byte(journal), 0o600); err != nil {
		t.Fatalf("write journal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "drizzle", "0001_init.sql"), []byte("SELECT 1;"), 0o600); err != nil {
		t.Fatalf("write 0001: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "drizzle", "0002_members.sql"), []byte("SELECT 2;"), 0o600); err != nil {
		t.Fatalf("write 0002: %v", err)
	}

	got, err := readMigrations(dir)
	if err != nil {
		t.Fatalf("readMigrations: %v", err)
	}
	want := []migration{
		{tag: "0001_init", sql: "SELECT 1;"},
		{tag: "0002_members", sql: "SELECT 2;"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("readMigrations = %+v, want %+v", got, want)
	}

	if err := os.WriteFile(filepath.Join(metaDir, "_journal.json"), []byte(`{"entries":[]}`), 0o600); err != nil {
		t.Fatalf("write empty journal: %v", err)
	}
	if _, err := readMigrations(dir); err == nil {
		t.Error("expected error for empty journal")
	}

	if err := os.WriteFile(filepath.Join(dir, "outside.sql"), []byte("SELECT 9;"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(metaDir, "_journal.json"), []byte(`{"entries":[{"tag":"../outside"}]}`), 0o600); err != nil {
		t.Fatalf("write traversal journal: %v", err)
	}
	if _, err := readMigrations(dir); err == nil {
		t.Error("expected error for path escaping drizzle root")
	}
}

func TestReplaceDatabase(t *testing.T) {
	t.Parallel()

	got, err := replaceDatabase("postgres://localhost:55432/postgres?sslmode=disable", "test_db")
	if err != nil {
		t.Fatalf("replaceDatabase: %v", err)
	}
	const want = "postgres://localhost:55432/test_db?sslmode=disable"
	if got != want {
		t.Errorf("replaceDatabase = %q, want %q", got, want)
	}

	for _, bad := range []string{"", "http://localhost/db", "host=localhost dbname=postgres"} {
		if _, err := replaceDatabase(bad, "test_db"); err == nil {
			t.Errorf("replaceDatabase(%q) expected error", bad)
		}
	}
}

func TestTemplateNameReflectsTagAndContentBoundaries(t *testing.T) {
	t.Parallel()

	a := templateName([]migration{{tag: "0001", sql: "AB"}, {tag: "0002", sql: "C"}})
	b := templateName([]migration{{tag: "0001", sql: "A"}, {tag: "0002", sql: "BC"}})
	c := templateName([]migration{{tag: "0001", sql: "AB"}, {tag: "0003", sql: "C"}})

	if !strings.HasPrefix(a, "momo_summit_template_") {
		t.Fatalf("unexpected template name prefix: %q", a)
	}
	if a == b {
		t.Errorf("templateName collided across SQL boundaries: %q", a)
	}
	if a == c {
		t.Errorf("templateName ignored tag difference: %q", a)
	}
}
