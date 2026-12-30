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

const module = "github.com/ycvk/acorn"

// moduleRoot is the module's directory, seen from this package.
var moduleRoot = filepath.Join("..", "..")

// goFile is a Go file of the module: its package's directory relative to
// the module root ("." for the root package), its own path and its imports.
type goFile struct {
	dir, path string
	test      bool
	imports   []string
}

// moduleFiles lists the Go files of the module's packages, test files
// included, leaving out testdata, build output and the architecture tests
// themselves.
func moduleFiles(t *testing.T) []goFile {
	t.Helper()
	var files []goFile
	err := filepath.WalkDir(moduleRoot, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(moduleRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			name := entry.Name()
			if rel != "." && (strings.HasPrefix(name, ".") || name == "testdata" || name == "dist" || rel == "tests") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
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
		files = append(files, goFile{dir: filepath.ToSlash(filepath.Dir(rel)), path: rel, test: strings.HasSuffix(path, "_test.go"), imports: imports})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", moduleRoot, err)
	}
	return files
}

// packageDir is the directory of a package of this module relative to the
// module root, or false for another module's package.
func packageDir(importPath string) (string, bool) {
	if importPath == module {
		return ".", true
	}
	rest, ok := strings.CutPrefix(importPath, module+"/")
	return rest, ok
}

// TestDependencyDirectionNoCycle enforces the Clean Slim Layers dependency
// direction: packages may only import packages in the same or a strictly
// lower layer. This prevents architectural drift.
//
// Layer 0: core (the kernel's types, contracts, ports, tool registry interfaces)
// Layer 2: config, cron, history, store, redact, mcp, acp, claudecode, codex, tools, webaccess, skills, local, textedit, review
// Layer 3: runtime (executor, per-run assembly, middleware, projection)
// Layer 4: api
// Layer 5: the root package acorn (the kernel's assembly), acorntest
var layerRank = map[string]int{
	"core":       0,
	"acp":        2,
	"claudecode": 2,
	"codex":      2,
	"config":     2,
	"cron":       2,
	"history":    2,
	"store":      2,
	"redact":     2,
	"mcp":        2,
	"tools":      2,
	"webaccess":  2,
	"skills":     2,
	"local":      2,
	"textedit":   2,
	"review":     2,
	"runtime":    3,
	"api":        4,
	"acorn":      5,
	"acorntest":  5,
}

// layerForPkg ranks a package by the last segment of its directory; the
// root package is acorn.
func layerForPkg(dir string) int {
	if dir == "." {
		return layerRank["acorn"]
	}
	parts := strings.Split(dir, "/")
	if rank, ok := layerRank[parts[len(parts)-1]]; ok {
		return rank
	}
	return -1
}

func TestDependencyDirectionNoCycle(t *testing.T) {
	for _, file := range moduleFiles(t) {
		if file.test {
			continue
		}
		importerLayer := layerForPkg(file.dir)
		if importerLayer < 0 {
			t.Errorf("package %s has no layer; give it one in layerRank", file.dir)
			continue
		}
		for _, imp := range file.imports {
			dir, ok := packageDir(imp)
			if !ok {
				continue
			}
			importedLayer := layerForPkg(dir)
			if importedLayer < 0 {
				t.Errorf("%s imports %s, which has no layer; give it one in layerRank", file.dir, dir)
				continue
			}
			if importedLayer > importerLayer {
				t.Errorf("dependency direction violation: %s (layer %d) imports %s (layer %d) — packages may only import same or lower layers",
					file.dir, importerLayer, dir, importedLayer)
			}
		}
	}
}

// TestOnlyTheRootPackageImportsTheStore keeps the store behind the root
// package, which assembles the kernel; the kernel's other packages depend on
// core's interfaces.
func TestOnlyTheRootPackageImportsTheStore(t *testing.T) {
	var violations []string
	for _, file := range moduleFiles(t) {
		if file.test || file.dir == "." || file.dir == "store" {
			continue
		}
		if slices.Contains(file.imports, module+"/store") {
			violations = append(violations, file.path)
		}
	}
	if len(violations) > 0 {
		t.Fatalf("the store is imported outside the root package: %s", strings.Join(violations, ", "))
	}
}

// TestGoModDependsOnNoProduct keeps the kernel unaware of its products: its
// module requires neither Oak nor MyGo, which only the app's window uses.
func TestGoModDependsOnNoProduct(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for _, product := range []string{"github.com/ycvk/oak", "github.com/egoist/mygo"} {
		if strings.Contains(string(data), product) {
			t.Errorf("go.mod depends on %s", product)
		}
	}
}
