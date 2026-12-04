package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	// RE2-compatible statement-leading SET check (excludes UPDATE ... SET).
	reLeadingSet = regexp.MustCompile(`(?i)(^|;)\s*SET\s+(\w+)`)

	forbiddenSQLPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bLISTEN\b`),
		regexp.MustCompile(`(?i)\bNOTIFY\b`),
		regexp.MustCompile(`(?i)\bPREPARE\b`),
		regexp.MustCompile(`(?i)\bpg_advisory\w*`),
		regexp.MustCompile(`(?i)\bnow\s*\(`),
		regexp.MustCompile(`(?i)\bCURRENT_DATE\b`),
		regexp.MustCompile(`(?i)\bCURRENT_TIMESTAMP\b`),
		regexp.MustCompile(`(?i)\bLOCALTIMESTAMP\b`),
		regexp.MustCompile(`(?i)\bclock_timestamp\s*\(`),
		regexp.MustCompile(`(?i)\btransaction_timestamp\s*\(`),
		regexp.MustCompile(`(?i)\bdate_trunc\s*\(`),
	}
)

// TestSQLGuardInvariants applies sqlViolations to every SQL string literal
// in the package's non-test sources.
func TestSQLGuardInvariants(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read postgres dir: %v", err)
	}

	fset := token.NewFileSet()
	checkedSQL := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || filepath.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil || !looksLikeSQL(val) {
				return true
			}
			checkedSQL++
			pos := fset.Position(lit.Pos())
			for _, problem := range sqlViolations(name, val) {
				t.Errorf("%s:%d: %s", pos.Filename, pos.Line, problem)
			}
			return true
		})
	}

	if checkedSQL == 0 {
		t.Fatal("expected at least one SQL literal in internal/postgres to be verified")
	}
}

// sqlViolations returns the rules the SQL text from file breaks:
//   - only outbox.go and cutover.go touch discord_notifications, and always
//     name the 'attendance' family;
//   - a SET outside UPDATE must be SET LOCAL, since the transaction pooler
//     shares sessions;
//   - no pooler-unsafe statement or database clock in forbiddenSQLPatterns.
func sqlViolations(file, sql string) []string {
	var problems []string
	lower := strings.ToLower(sql)
	if strings.Contains(lower, "discord_notifications") {
		if file != "outbox.go" && file != "cutover.go" {
			problems = append(problems, "SQL touching discord_notifications must live in outbox.go or cutover.go")
		}
		if !strings.Contains(lower, "'attendance'") {
			problems = append(problems, "SQL touching discord_notifications must explicitly include 'attendance'")
		}
	}
	for _, match := range reLeadingSet.FindAllStringSubmatch(sql, -1) {
		if !strings.EqualFold(match[2], "LOCAL") {
			problems = append(problems, "non-LOCAL session SET is forbidden under PgBouncer transaction pooling")
		}
	}
	for _, pat := range forbiddenSQLPatterns {
		if pat.MatchString(sql) {
			problems = append(problems, "SQL matches forbidden pooler/timezone pattern "+pat.String())
		}
	}
	return problems
}

// TestSQLViolationsCatchesEachRule checks the guard itself: every rule fires
// on a statement that breaks it, and the lookalikes stay clean.
func TestSQLViolationsCatchesEachRule(t *testing.T) {
	t.Parallel()
	const outsideOutbox = "SQL touching discord_notifications must live in outbox.go or cutover.go"
	const noFamily = "SQL touching discord_notifications must explicitly include 'attendance'"
	const sessionSet = "non-LOCAL session SET is forbidden under PgBouncer transaction pooling"
	forbidden := func(i int) string {
		return "SQL matches forbidden pooler/timezone pattern " + forbiddenSQLPatterns[i].String()
	}
	tests := []struct {
		file, sql string
		want      []string
	}{
		{"queries.go", "SELECT id FROM public.sessions WHERE status = $1", nil},
		{"ask.go", "UPDATE public.sessions SET status = $1 WHERE id = $2", nil},
		{"db.go", "SET LOCAL statement_timeout = '5s'", nil},
		{"db.go", "SELECT listener_count, notify_at, prepared, renow() FROM public.members", nil},
		{"outbox.go", "SELECT id FROM public.discord_notifications WHERE family = 'attendance'", nil},
		{"cutover.go", "SELECT count(*) FROM public.discord_notifications WHERE family = 'attendance'", nil},
		{"queries.go", "SELECT id FROM public.discord_notifications WHERE family = 'attendance'", []string{outsideOutbox}},
		{"outbox.go", "SELECT id FROM public.discord_notifications", []string{noFamily}},
		{"queries.go", "DELETE FROM public.discord_notifications", []string{outsideOutbox, noFamily}},
		{"db.go", "SET statement_timeout = '5s'", []string{sessionSet}},
		{"db.go", "SELECT 1; set search_path TO public", []string{sessionSet}},
		{"db.go", "LISTEN attendance", []string{forbidden(0)}},
		{"db.go", "NOTIFY attendance", []string{forbidden(1)}},
		{"db.go", "PREPARE q AS SELECT 1", []string{forbidden(2)}},
		{"db.go", "SELECT pg_advisory_xact_lock(1)", []string{forbidden(3)}},
		{"db.go", "SELECT now ()", []string{forbidden(4)}},
		{"db.go", "SELECT current_date", []string{forbidden(5)}},
		{"db.go", "SELECT CURRENT_TIMESTAMP", []string{forbidden(6)}},
		{"db.go", "SELECT LOCALTIMESTAMP", []string{forbidden(7)}},
		{"db.go", "SELECT clock_timestamp()", []string{forbidden(8)}},
		{"db.go", "SELECT transaction_timestamp()", []string{forbidden(9)}},
		{"db.go", "SELECT date_trunc('day', $1::timestamptz)", []string{forbidden(10)}},
	}
	covered := make(map[string]bool)
	for _, tc := range tests {
		got := sqlViolations(tc.file, tc.sql)
		if !slices.Equal(got, tc.want) {
			t.Errorf("sqlViolations(%q, %q) = %q, want %q", tc.file, tc.sql, got, tc.want)
		}
		for _, problem := range tc.want {
			covered[problem] = true
		}
	}
	for i := range forbiddenSQLPatterns {
		if !covered[forbidden(i)] {
			t.Errorf("no case breaks forbidden pattern %s", forbiddenSQLPatterns[i])
		}
	}
}

func looksLikeSQL(s string) bool {
	upper := strings.ToUpper(s)
	return strings.Contains(upper, "SELECT ") ||
		strings.Contains(upper, "FROM PUBLIC.") ||
		strings.Contains(upper, "INSERT ") ||
		strings.Contains(upper, "UPDATE ") ||
		strings.Contains(upper, "DELETE ")
}
