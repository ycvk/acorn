package architecture_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const myGoModule = "github.com/egoist/mygo"

// goImports calls fn with the directory, relative to root, and the imports
// of every non-test Go file under root.
func goImports(t *testing.T, root string, fn func(dir, path string, imports []string)) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "dist") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		imports := make([]string, 0, len(file.Imports))
		for _, imp := range file.Imports {
			imports = append(imports, strings.Trim(imp.Path.Value, `"`))
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(filepath.Dir(rel)), filepath.ToSlash(rel), imports)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
}

// TestOnlyTheWindowAndTheAppImportMyGo keeps MyGo out of the kernel and the
// rest of the product: only the window's package and the app's entry use it.
func TestOnlyTheWindowAndTheAppImportMyGo(t *testing.T) {
	allowed := []string{"internal/oak/ui", "cmd/oak"}
	goImports(t, filepath.Join("..", ".."), func(dir, path string, imports []string) {
		for _, imp := range imports {
			if (imp == myGoModule || strings.HasPrefix(imp, myGoModule+"/")) && !slices.Contains(allowed, dir) {
				t.Errorf("%s imports %s", path, imp)
			}
		}
	})
}

// TestTheWindowUsesOnlyTheServices keeps the window on the kernel's and the
// product's services: it reaches no runtime, store or composition root.
func TestTheWindowUsesOnlyTheServices(t *testing.T) {
	forbidden := []string{
		"github.com/ycvk/acorn/internal/runtime",
		"github.com/ycvk/acorn/internal/store",
		"github.com/ycvk/acorn/internal/oak/store",
		"github.com/ycvk/acorn/internal/wire",
	}
	goImports(t, filepath.Join("..", "..", "internal", "oak", "ui"), func(_, path string, imports []string) {
		for _, imp := range imports {
			if slices.Contains(forbidden, imp) {
				t.Errorf("internal/oak/ui/%s imports %s", path, imp)
			}
		}
	})
}
