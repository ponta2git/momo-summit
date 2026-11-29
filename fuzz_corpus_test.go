package main

import (
	"errors"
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

	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() || path == "." {
			return err
		}
		name := entry.Name()
		switch {
		case name == "testdata":
			checkFuzzCorpus(t, filepath.Dir(path))
			return filepath.SkipDir
		case path == "private", name == "vendor", strings.HasPrefix(name, "."), strings.HasPrefix(name, "_"):
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkFuzzCorpus(t *testing.T, dir string) {
	t.Helper()
	corpus := filepath.Join(dir, "testdata", "fuzz")
	entries, err := os.ReadDir(corpus)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := build.Default.ImportDir(dir, 0)
	if err != nil {
		t.Fatalf("%s: %v", corpus, err)
	}
	targets := make(map[string]bool)
	for _, name := range slices.Concat(pkg.TestGoFiles, pkg.XTestGoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && isFuzzTarget(fn) {
				targets[fn.Name.Name] = true
			}
		}
	}
	for _, entry := range entries {
		if entry.IsDir() && !targets[entry.Name()] {
			t.Errorf("%s has no matching func %s(*testing.F) in %s", filepath.Join(corpus, entry.Name()), entry.Name(), dir)
		}
	}
}

func isFuzzTarget(fn *ast.FuncDecl) bool {
	suffix, ok := strings.CutPrefix(fn.Name.Name, "Fuzz")
	first, _ := utf8.DecodeRuneInString(suffix)
	if !ok || unicode.IsLower(first) || fn.Recv != nil || fn.Type.TypeParams != nil ||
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
