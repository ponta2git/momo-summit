package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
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
			if err != nil {
				return true
			}
			if !looksLikeSQL(val) {
				return true
			}
			checkedSQL++
			pos := fset.Position(lit.Pos())

			if strings.Contains(strings.ToLower(val), "discord_notifications") {
				if name != "outbox.go" && name != "cutover.go" {
					t.Errorf("%s:%d: SQL touching discord_notifications must live in outbox.go or cutover.go", pos.Filename, pos.Line)
				}
				if !strings.Contains(strings.ToLower(val), "'attendance'") {
					t.Errorf("%s:%d: SQL touching discord_notifications must explicitly include 'attendance'", pos.Filename, pos.Line)
				}
			}

			for _, match := range reLeadingSet.FindAllStringSubmatch(val, -1) {
				if len(match) >= 3 && !strings.EqualFold(match[2], "LOCAL") {
					t.Errorf("%s:%d: non-LOCAL session SET is forbidden under PgBouncer transaction pooling", pos.Filename, pos.Line)
				}
			}

			for _, pat := range forbiddenSQLPatterns {
				if pat.MatchString(val) {
					t.Errorf("%s:%d: SQL matches forbidden pooler/timezone pattern %q", pos.Filename, pos.Line, pat.String())
				}
			}
			return true
		})
	}

	if checkedSQL == 0 {
		t.Fatal("expected at least one SQL literal in internal/postgres to be verified")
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
