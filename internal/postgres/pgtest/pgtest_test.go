package pgtest

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReadMigrations checks that migrations are read in journal order from
// the drizzle directory, and that a broken journal, a missing script or a
// tag escaping the directory is refused.
func TestReadMigrations(t *testing.T) {
	t.Parallel()
	const journal = "drizzle/meta/_journal.json"
	scripts := map[string]string{"drizzle/0001_init.sql": "SELECT 1;", "drizzle/0002_members.sql": "SELECT 2;"}
	with := func(files map[string]string) map[string]string {
		all := map[string]string{"outside.sql": "SELECT 9;"}
		for name, body := range scripts {
			all[name] = body
		}
		for name, body := range files {
			all[name] = body
		}
		return all
	}

	tests := []struct {
		name  string
		files map[string]string
		want  []migration // nil expects an error
	}{
		{
			name:  "journal order",
			files: with(map[string]string{journal: `{"entries":[{"tag":"0001_init"},{"tag":"0002_members"}]}`}),
			want:  []migration{{tag: "0001_init", sql: "SELECT 1;"}, {tag: "0002_members", sql: "SELECT 2;"}},
		},
		{
			name:  "journal order over file names",
			files: with(map[string]string{journal: `{"entries":[{"tag":"0002_members"},{"tag":"0001_init"}]}`}),
			want:  []migration{{tag: "0002_members", sql: "SELECT 2;"}, {tag: "0001_init", sql: "SELECT 1;"}},
		},
		{name: "missing journal", files: with(nil)},
		{name: "malformed journal", files: with(map[string]string{journal: `{"entries":[`})},
		{name: "empty journal", files: with(map[string]string{journal: `{"entries":[]}`})},
		{name: "missing script", files: with(map[string]string{journal: `{"entries":[{"tag":"0003_absent"}]}`})},
		{name: "tag escaping drizzle", files: with(map[string]string{journal: `{"entries":[{"tag":"../outside"}]}`})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, body := range tc.files {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
					t.Fatalf("mkdir for %s: %v", name, err)
				}
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatalf("write %s: %v", name, err)
				}
			}

			got, err := readMigrations(dir)
			if tc.want == nil {
				if err == nil {
					t.Fatalf("readMigrations = %+v, want an error", got)
				}
				return
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("readMigrations = (%+v, %v), want %+v", got, err, tc.want)
			}
		})
	}
}

// TestReplaceDatabase checks that only the database name changes in a
// postgres URL, and that a refusal never repeats the URL, which may carry a
// password.
func TestReplaceDatabase(t *testing.T) {
	t.Parallel()
	tests := []struct {
		adminURL string
		want     string // empty expects an error
	}{
		{"postgres://localhost:55432/postgres?sslmode=disable", "postgres://localhost:55432/test_db?sslmode=disable"},
		{"postgresql://user:pw@db.example:5432/admin", "postgresql://user:pw@db.example:5432/test_db"},
		{"postgres://localhost", "postgres://localhost/test_db"},
		{"", ""},
		{"http://user:pw-canary@localhost/db", ""},
		{"host=localhost password=pw-canary dbname=postgres", ""},
	}
	for _, tc := range tests {
		got, err := replaceDatabase(tc.adminURL, "test_db")
		if tc.want == "" {
			if err == nil || strings.Contains(err.Error(), "canary") {
				t.Errorf("replaceDatabase(%q) = (%q, %v), want an error without the URL", tc.adminURL, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("replaceDatabase(%q) = (%q, %v), want %q", tc.adminURL, got, err, tc.want)
		}
	}
}

// TestTemplateNameIdentifiesMigrations proves, over every list of one or
// two migrations whose tag and script are strings of up to two letters from
// {A, B}, that two lists share a template name only when they are equal.
// The small alphabet makes text shifting across tag and script boundaries
// as likely as possible.
func TestTemplateNameIdentifiesMigrations(t *testing.T) {
	t.Parallel()
	texts := []string{"", "A", "B", "AA", "AB", "BA", "BB"}
	var single []migration
	for _, tag := range texts {
		for _, sql := range texts {
			single = append(single, migration{tag: tag, sql: sql})
		}
	}
	lists := make([][]migration, 0, len(single)*(len(single)+1))
	for _, m := range single {
		lists = append(lists, []migration{m})
		for _, n := range single {
			lists = append(lists, []migration{m, n})
		}
	}

	owner := make(map[string][]migration, len(lists))
	for _, list := range lists {
		name := templateName(list)
		if !strings.HasPrefix(name, "momo_summit_template_") || len(name) != len("momo_summit_template_")+16 {
			t.Fatalf("templateName(%+v) = %q, want momo_summit_template_ and 16 hex digits", list, name)
		}
		if again := templateName(slices.Clone(list)); again != name {
			t.Fatalf("templateName(%+v) = %q then %q", list, name, again)
		}
		if prev, ok := owner[name]; ok {
			t.Fatalf("templateName(%+v) = templateName(%+v) = %q", list, prev, name)
		}
		owner[name] = list
	}
}
