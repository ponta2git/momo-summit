package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// Go silently ignores a corpus left in testdata/fuzz after its target is renamed.
func TestFuzzCorpusTargets(t *testing.T) {
	t.Parallel()

	orphans, err := findOrphanFuzzCorpora(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, orphan := range orphans {
		t.Errorf("%s has no matching func %s(*testing.F) in %s", orphan, filepath.Base(orphan), filepath.Dir(filepath.Dir(filepath.Dir(orphan))))
	}
}

func TestFindOrphanFuzzCorpora(t *testing.T) {
	t.Parallel()

	t.Run("accepts matching targets and skips private or nested modules", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeTestFile(t, root, "pkg/internal_test.go", `package pkg
import t "testing"
func FuzzInternal(f *t.F) {}
func Fuzz(f *t.F) {}
`)
		writeTestFile(t, root, "pkg/external_test.go", `package pkg_test
import . "testing"
func FuzzExternal(f *F) {}
`)
		writeTestFile(t, root, "pkg/testdata/fuzz/FuzzInternal/seed", "go test fuzz v1\n")
		writeTestFile(t, root, "pkg/testdata/fuzz/Fuzz/seed", "go test fuzz v1\n")
		writeTestFile(t, root, "pkg/testdata/fuzz/FuzzExternal/seed", "go test fuzz v1\n")
		writeTestFile(t, root, "private/testdata/fuzz/FuzzIgnored/seed", "go test fuzz v1\n")
		writeTestFile(t, root, "tools/go.mod", "module tools\n\ngo 1.27\n")
		writeTestFile(t, root, "tools/testdata/fuzz/FuzzNestedModule/seed", "go test fuzz v1\n")

		orphans, err := findOrphanFuzzCorpora(root)
		if err != nil {
			t.Fatalf("findOrphanFuzzCorpora: %v", err)
		}
		if len(orphans) != 0 {
			t.Fatalf("orphans = %v, want none", orphans)
		}
	})

	t.Run("reports renamed targets and invalid fuzz signatures", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeTestFile(t, root, "pkg/target_test.go", `package pkg
import "testing"

type receiver struct{}

func FuzzValid(f *testing.F)          {}
func FuzzWrongArg(t *testing.T)       {}
func FuzzGeneric[T any](f *testing.F) {}
func (receiver) FuzzMethod(*testing.F) {}
func Fuzzlower(f *testing.F)          {}
func FuzzReturns(f *testing.F) int    { return 0 }
`)
		for _, name := range []string{
			"FuzzValid",
			"FuzzRenamed",
			"FuzzWrongArg",
			"FuzzGeneric",
			"FuzzMethod",
			"Fuzzlower",
			"FuzzReturns",
		} {
			writeTestFile(t, root, filepath.Join("pkg/testdata/fuzz", name, "seed"), "go test fuzz v1\n")
		}

		orphans, err := findOrphanFuzzCorpora(root)
		if err != nil {
			t.Fatalf("findOrphanFuzzCorpora: %v", err)
		}
		want := []string{
			"pkg/testdata/fuzz/FuzzGeneric",
			"pkg/testdata/fuzz/FuzzMethod",
			"pkg/testdata/fuzz/FuzzRenamed",
			"pkg/testdata/fuzz/FuzzReturns",
			"pkg/testdata/fuzz/FuzzWrongArg",
			"pkg/testdata/fuzz/Fuzzlower",
		}
		if !slices.Equal(orphans, want) {
			t.Fatalf("orphans = %v, want %v", orphans, want)
		}
	})

	t.Run("fails when corpus lives outside a Go package", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeTestFile(t, root, "empty/testdata/fuzz/FuzzLost/seed", "go test fuzz v1\n")

		if _, err := findOrphanFuzzCorpora(root); err == nil {
			t.Fatal("expected error for corpus directory without Go package, got nil")
		}
	})
}

func writeTestFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func findOrphanFuzzCorpora(root string) ([]string, error) {
	var orphans []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() || path == root {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		name := entry.Name()
		switch {
		case name == "testdata":
			found, err := orphanFuzzCorporaInPkg(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			orphans = append(orphans, found...)
			return filepath.SkipDir
		case filepath.ToSlash(rel) == "private", name == "vendor", strings.HasPrefix(name, "."), strings.HasPrefix(name, "_"):
			return filepath.SkipDir
		case hasRegularFile(filepath.Join(path, "go.mod")):
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(orphans)
	return orphans, nil
}

func orphanFuzzCorporaInPkg(root, pkgDir string) ([]string, error) {
	corpus := filepath.Join(pkgDir, "testdata", "fuzz")
	entries, err := os.ReadDir(corpus)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pkg, err := build.Default.ImportDir(pkgDir, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", corpus, err)
	}
	targets := make(map[string]bool)
	for _, name := range slices.Concat(pkg.TestGoFiles, pkg.XTestGoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(pkgDir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && isFuzzTarget(fn) {
				targets[fn.Name.Name] = true
			}
		}
	}
	var orphans []string
	for _, entry := range entries {
		if entry.IsDir() && !targets[entry.Name()] {
			rel, err := filepath.Rel(root, filepath.Join(corpus, entry.Name()))
			if err != nil {
				return nil, err
			}
			orphans = append(orphans, filepath.ToSlash(rel))
		}
	}
	return orphans, nil
}

func hasRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func isFuzzTarget(fn *ast.FuncDecl) bool {
	suffix, ok := strings.CutPrefix(fn.Name.Name, "Fuzz")
	first, _ := utf8.DecodeRuneInString(suffix)
	if !ok || unicode.IsLower(first) || fn.Recv != nil || fn.Type.TypeParams.NumFields() != 0 ||
		fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 0 {
		return false
	}
	ptr, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	// Match cmd/go's discovery rules, including renamed or dot imports of
	// testing. The generated test main type-checks the actual *testing.F.
	switch typ := ptr.X.(type) {
	case *ast.SelectorExpr:
		return typ.Sel.Name == "F"
	case *ast.Ident:
		return typ.Name == "F"
	}
	return false
}
