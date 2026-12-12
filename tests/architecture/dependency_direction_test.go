package architecture_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestDependencyDirectionNoCycle enforces the Clean Slim Layers dependency
// direction: packages may only import packages in the same or a strictly
// lower layer. This prevents architectural drift.
//
// Layer 0: core (domain types, contracts, ports, tool registry interfaces), oak/domain (product types)
// Layer 2: cron, history, store, redact, presence, memory, news, wake, notify, knowledge, watch, mcp, tools, webaccess, skills, workstation, views, settings, config, textedit, review
// Layer 3: runtime (executor, per-run assembly, middleware, projection), oak/agent (what the product adds to runs)
// Layer 4: api
// Layer 5: wire
// Layer 6: cli

var layerRank = map[string]int{
	"core":        0,
	"domain":      0,
	"config":      2,
	"cron":        2,
	"history":     2,
	"store":       2,
	"redact":      2,
	"presence":    2,
	"memory":      2,
	"news":        2,
	"wake":        2,
	"notify":      2,
	"knowledge":   2,
	"watch":       2,
	"mcp":         2,
	"tools":       2,
	"webaccess":   2,
	"skills":      2,
	"workstation": 2,
	"views":       2,
	"settings":    2,
	"textedit":    2,
	"review":      2,
	"agent":       3,
	"runtime":     3,
	"api":         4,
	"wire":        5,
	"cli":         6,
}

func layerForPkg(internalPkg string) int {
	parts := strings.Split(internalPkg, "/")
	base := parts[len(parts)-1]
	if rank, ok := layerRank[base]; ok {
		return rank
	}
	if rank, ok := layerRank[parts[0]]; ok {
		return rank
	}
	return -1
}

func TestDependencyDirectionNoCycle(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}

		rel, _ := filepath.Rel(root, path)
		dir := filepath.Dir(rel)
		if dir == "." {
			return nil
		}
		importerPkg := strings.ReplaceAll(dir, string(filepath.Separator), "/")
		importerLayer := layerForPkg(importerPkg)
		if importerLayer < 0 {
			t.Errorf("package %s has no layer; give it one in layerRank", importerPkg)
			return nil
		}

		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", path, err)
			return nil
		}

		for _, imp := range file.Imports {
			impPath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(impPath, "github.com/ycvk/acorn/internal/") {
				continue
			}
			internalPkg := strings.TrimPrefix(impPath, "github.com/ycvk/acorn/internal/")
			importedLayer := layerForPkg(internalPkg)
			if importedLayer < 0 {
				t.Errorf("%s imports %s, which has no layer; give it one in layerRank", importerPkg, internalPkg)
				continue
			}
			if importedLayer > importerLayer {
				t.Errorf("dependency direction violation: %s (layer %d) imports %s (layer %d) — packages may only import same or lower layers",
					importerPkg, importerLayer, internalPkg, importedLayer)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
}

// TestNoDirectStoreImportOutsideWire checks that packages outside wire/
// do not import internal/store directly.
func TestNoDirectStoreImportOutsideWire(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	violations := []string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		pkgDir := filepath.Dir(rel)
		if pkgDir == "store" || pkgDir == "wire" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), `"github.com/ycvk/acorn/internal/store"`) {
			violations = append(violations, rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("internal/store imported outside wire/ by: %s", strings.Join(violations, ", "))
	}
}

const productPrefix = "github.com/ycvk/acorn/internal/oak/"

const testsOnly = "tests"

// productImportExceptions are the kernel's imports of product packages that
// the layering has yet to undo, as "importer -> imported" under internal/;
// testsOnly marks imports only test files may still make.
var productImportExceptions = map[string]string{
	"api -> oak/domain":      "",
	"api -> oak/knowledge":   testsOnly,
	"api -> oak/presence":    "",
	"api -> oak/settings":    "",
	"api -> oak/views":       "",
	"api -> oak/wake":        "",
	"runtime -> oak/domain":  testsOnly,
	"store -> oak/domain":    "",
	"store -> oak/memory":    testsOnly,
	"store -> oak/settings":  testsOnly,
	"tools -> oak/domain":    "",
	"tools -> oak/knowledge": "",
	"tools -> oak/memory":    "",
	"tools -> oak/settings":  testsOnly,
	"tools -> oak/views":     "",
	"tools -> oak/watch":     "",
}

// TestKernelDoesNotImportProduct keeps the kernel unaware of the product:
// only the product's own packages under internal/oak and the composition
// packages wire and cli import internal/oak. Test files count, since the
// kernel leaves this repository with its tests.
func TestKernelDoesNotImportProduct(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	found := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		importer := filepath.ToSlash(filepath.Dir(rel))
		top, _, _ := strings.Cut(importer, "/")
		if top == "oak" || top == "wire" || top == "cli" {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if !strings.HasPrefix(importPath, productPrefix) {
				continue
			}
			pair := importer + " -> " + strings.TrimPrefix(importPath, "github.com/ycvk/acorn/internal/")
			found[pair] = true
			scope, excepted := productImportExceptions[pair]
			if !excepted || (scope == testsOnly && !strings.HasSuffix(path, "_test.go")) {
				t.Errorf("kernel package imports a product package: %s (%s)", pair, filepath.ToSlash(rel))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal: %v", err)
	}
	var stale []string
	for pair := range productImportExceptions {
		if !found[pair] {
			stale = append(stale, pair)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("exceptions for imports that no longer exist; remove them:\n%s", strings.Join(stale, "\n"))
	}
}
