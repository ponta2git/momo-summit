// Package pgtest provisions disposable PostgreSQL databases with the momo-db
// schema for integration tests. The schema comes from a momo-db checkout: its
// migrations are applied once into a template database, and every test gets
// its own copy. Import it only from tests.
package pgtest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" database/sql driver
)

const (
	// EnvAdminURL names the environment variable holding a PostgreSQL 18 URL
	// whose role may create and drop databases. Integration tests skip when it
	// is unset.
	EnvAdminURL = "MOMO_SUMMIT_TEST_DATABASE_URL"
	// EnvMomoDBDir names the environment variable holding the absolute path of
	// a momo-db checkout. It is required whenever EnvAdminURL is set.
	EnvMomoDBDir = "MOMO_DB_DIR"
)

// SessionTimeZone is the database default TimeZone of every test database. It
// is neither UTC nor JST so SQL that depends on the session zone fails tests.
const SessionTimeZone = "America/Los_Angeles"

const (
	setupTimeout    = 30 * time.Second
	templateTimeout = 3 * time.Minute

	// Migrations seed rows (members and the accounts and aliases referring to
	// them); tests start from empty tables of the bot instead.
	clearSeedSQL = `
TRUNCATE public.members, public.sessions, public.weekly_ask_schedules, public.responses,
         public.held_events, public.held_event_participants, public.discord_notifications
RESTART IDENTITY CASCADE`
)

type templateKey struct {
	adminURL  string
	momoDBDir string
}

type migration struct {
	tag string
	sql string
}

var (
	templateMu    sync.Mutex
	templateNames = map[templateKey]string{}
)

// NewDatabase creates a database holding the momo-db schema with empty bot
// tables and returns its URL. The database is dropped when the test ends.
func NewDatabase(tb testing.TB) string {
	tb.Helper()

	adminURL, ok := os.LookupEnv(EnvAdminURL)
	if !ok || adminURL == "" {
		tb.Skipf("%s is not set; skipping PostgreSQL integration test", EnvAdminURL)
	}
	momoDBDir := os.Getenv(EnvMomoDBDir)
	// go test runs each package in its own directory, so a relative path
	// would resolve differently per package.
	if !filepath.IsAbs(momoDBDir) {
		tb.Fatalf("%s must be the absolute path of a momo-db checkout when %s is set", EnvMomoDBDir, EnvAdminURL)
	}

	name, err := randomDBName("momo_summit_test_")
	if err != nil {
		tb.Fatalf("random database name: %v", err)
	}
	dbURL, err := replaceDatabase(adminURL, name)
	if err != nil {
		tb.Fatal(err)
	}

	template, err := ensureTemplate(tb.Context(), adminURL, momoDBDir)
	if err != nil {
		tb.Fatalf("prepare momo-db template database: %v", err)
	}

	ctx, cancel := context.WithTimeout(tb.Context(), setupTimeout)
	defer cancel()
	admin := openDB(tb, adminURL)
	defer func() { _ = admin.Close() }()

	quoted := pgx.Identifier{name}.Sanitize()
	// Both names are generated hex identifiers quoted by pgx.Identifier.
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+quoted+" TEMPLATE "+pgx.Identifier{template}.Sanitize()); err != nil { //nolint:gosec // generated, quoted identifiers
		tb.Fatalf("create test database: %v", err)
	}
	tb.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.WithoutCancel(tb.Context()), setupTimeout)
		defer dropCancel()
		dropAdmin := openDB(tb, adminURL)
		defer func() { _ = dropAdmin.Close() }()
		if _, err := dropAdmin.ExecContext(dropCtx, "DROP DATABASE IF EXISTS "+quoted+" WITH (FORCE)"); err != nil {
			tb.Errorf("drop test database: %v", err)
		}
	})
	if _, err := admin.ExecContext(ctx, "ALTER DATABASE "+quoted+" SET timezone TO '"+SessionTimeZone+"'"); err != nil {
		tb.Fatalf("set test database timezone: %v", err)
	}
	return dbURL
}

// Open opens a database/sql handle to dbURL that is closed when the test ends.
func Open(tb testing.TB, dbURL string) *sql.DB {
	tb.Helper()
	db := openDB(tb, dbURL)
	tb.Cleanup(func() { _ = db.Close() })
	return db
}

// ensureTemplate returns the template database for the migrations in
// momoDBDir, building it on first use. Its name is derived from the migration
// contents, so it is reused across test processes until the migrations change.
func ensureTemplate(ctx context.Context, adminURL, momoDBDir string) (string, error) {
	templateMu.Lock()
	defer templateMu.Unlock()
	key := templateKey{adminURL: adminURL, momoDBDir: momoDBDir}
	if name, ok := templateNames[key]; ok {
		return name, nil
	}

	migrations, err := readMigrations(momoDBDir)
	if err != nil {
		return "", err
	}
	name := templateName(migrations)

	buildCtx, cancel := context.WithTimeout(ctx, templateTimeout)
	defer cancel()
	if err := buildTemplate(buildCtx, adminURL, name, migrations); err != nil {
		return "", err
	}
	templateNames[key] = name
	return name, nil
}

func templateName(migrations []migration) string {
	sum := sha256.New()
	sum.Write([]byte(clearSeedSQL))
	for _, m := range migrations {
		sum.Write([]byte{0})
		sum.Write([]byte(m.tag))
		sum.Write([]byte{0})
		sum.Write([]byte(m.sql))
	}
	return "momo_summit_template_" + hex.EncodeToString(sum.Sum(nil))[:16]
}

// buildTemplate applies the migrations to a scratch database and renames it
// to name, so a template is either complete or absent. Parallel test processes
// may race; the loser of the rename drops its scratch copy.
func buildTemplate(ctx context.Context, adminURL, name string, migrations []migration) error {
	admin, err := sql.Open("pgx", adminURL)
	if err != nil {
		return fmt.Errorf("open admin database: %w", err)
	}
	defer func() { _ = admin.Close() }()

	var exists bool
	if err := admin.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
		return fmt.Errorf("look up template: %w", err)
	}
	if exists {
		return nil
	}

	scratchName, err := randomDBName("momo_summit_scratch_")
	if err != nil {
		return fmt.Errorf("random scratch name: %w", err)
	}
	scratchURL, err := replaceDatabase(adminURL, scratchName)
	if err != nil {
		return err
	}
	scratch := pgx.Identifier{scratchName}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+scratch); err != nil {
		return fmt.Errorf("create scratch database: %w", err)
	}
	published := false
	defer func() {
		if !published {
			dropCtx, dropCancel := context.WithTimeout(context.WithoutCancel(ctx), setupTimeout)
			defer dropCancel()
			_, _ = admin.ExecContext(dropCtx, "DROP DATABASE IF EXISTS "+scratch+" WITH (FORCE)")
		}
	}()

	if err := applyMigrations(ctx, scratchURL, migrations); err != nil {
		return err
	}

	_, err = admin.ExecContext(ctx, "ALTER DATABASE "+scratch+" RENAME TO "+pgx.Identifier{name}.Sanitize())
	// A concurrent rename reports duplicate_database, or unique_violation on
	// the catalog when both renames run at the same time.
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.Code == "42P04" || pgErr.Code == "23505") {
		return nil
	}
	if err != nil {
		return fmt.Errorf("publish template: %w", err)
	}
	published = true
	return nil
}

func applyMigrations(ctx context.Context, dbURL string, migrations []migration) error {
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		return fmt.Errorf("open scratch database: %w", err)
	}
	defer func() { _ = db.Close() }()
	// Without arguments pgx sends each script with the simple protocol, which
	// runs it as one implicit transaction like the momo-db migrator does.
	for _, m := range migrations {
		if _, err := db.ExecContext(ctx, m.sql); err != nil {
			return fmt.Errorf("apply momo-db migration %s: %w", m.tag, err)
		}
	}
	if _, err := db.ExecContext(ctx, clearSeedSQL); err != nil {
		return fmt.Errorf("clear seed rows: %w", err)
	}
	return nil
}

// readMigrations returns the momo-db migration scripts in the order recorded
// by drizzle/meta/_journal.json.
func readMigrations(momoDBDir string) ([]migration, error) {
	// Reads stay inside the checkout's drizzle directory.
	drizzle, err := os.OpenRoot(filepath.Join(momoDBDir, "drizzle"))
	if err != nil {
		return nil, fmt.Errorf("open momo-db drizzle directory: %w", err)
	}
	defer func() { _ = drizzle.Close() }()
	b, err := drizzle.ReadFile("meta/_journal.json")
	if err != nil {
		return nil, fmt.Errorf("read momo-db migration journal: %w", err)
	}
	var journal struct {
		Entries []struct {
			Tag string `json:"tag"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(b, &journal); err != nil {
		return nil, fmt.Errorf("parse momo-db migration journal: %w", err)
	}
	if len(journal.Entries) == 0 {
		return nil, errors.New("momo-db migration journal has no entries")
	}
	out := make([]migration, 0, len(journal.Entries))
	for _, e := range journal.Entries {
		script, err := drizzle.ReadFile(e.Tag + ".sql")
		if err != nil {
			return nil, fmt.Errorf("read momo-db migration %s: %w", e.Tag, err)
		}
		out = append(out, migration{tag: e.Tag, sql: string(script)})
	}
	return out, nil
}

func openDB(tb testing.TB, dbURL string) *sql.DB {
	tb.Helper()
	db, err := sql.Open("pgx", dbURL)
	if err != nil {
		tb.Fatalf("open database: %v", err)
	}
	return db
}

func replaceDatabase(adminURL, name string) (string, error) {
	u, err := url.Parse(adminURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return "", fmt.Errorf("%s must be a postgres:// URL", EnvAdminURL)
	}
	u.Path = "/" + name
	return u.String(), nil
}

func randomDBName(prefix string) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}
