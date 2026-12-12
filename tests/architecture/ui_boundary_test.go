package architecture_test

import (
	"slices"
	"strings"
	"testing"
)

const myGoModule = "github.com/egoist/mygo"

// TestOnlyTheWindowAndTheAppImportMyGo keeps MyGo out of the kernel and the
// rest of the product: only the window's package and the app's entry use it.
func TestOnlyTheWindowAndTheAppImportMyGo(t *testing.T) {
	allowed := []string{"internal/oak/ui", "cmd/oak"}
	for _, file := range moduleFiles(t) {
		for _, imp := range file.imports {
			if !file.test && (imp == myGoModule || strings.HasPrefix(imp, myGoModule+"/")) && !slices.Contains(allowed, file.dir) {
				t.Errorf("%s imports %s", file.path, imp)
			}
		}
	}
}

// TestTheWindowUsesOnlyTheServices keeps the window on the kernel's and the
// product's services: it reaches no runtime, store or composition root.
func TestTheWindowUsesOnlyTheServices(t *testing.T) {
	forbidden := []string{
		module + "/runtime",
		module + "/store",
		module + "/internal/oak/store",
		module + "/internal/wire",
	}
	for _, file := range moduleFiles(t) {
		if file.test || file.dir != "internal/oak/ui" {
			continue
		}
		for _, imp := range file.imports {
			if slices.Contains(forbidden, imp) {
				t.Errorf("%s imports %s", file.path, imp)
			}
		}
	}
}
