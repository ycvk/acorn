package architecture_test

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// clientProjectionBoundaryFiles are the client-facing projection and DTO
// files of the kernel and the product. They must not import internal/runtime —
// runtime-owned types must not leak into what interfaces are given.
var clientProjectionBoundaryFiles = []string{
	"internal/api/projection.go",
	"internal/api/run_events.go",
	"internal/api/projection_helpers.go",
	"internal/api/event_service.go",
	"internal/api/thread_service.go",
	"internal/api/dto_skills.go",
	"internal/api/services.go",
	"internal/oak/api/projection.go",
	"internal/oak/api/views.go",
	"internal/oak/api/dto_settings.go",
	"internal/oak/api/services.go",
}

func TestClientProjectionBoundaryDoesNotImportRuntimeTypes(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	var offenders []string
	for _, rel := range clientProjectionBoundaryFiles {
		file, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse imports for %s: %v", rel, err)
		}
		for _, item := range file.Imports {
			importPath := strings.Trim(item.Path.Value, `"`)
			if importPath == "github.com/ycvk/acorn/internal/runtime" {
				offenders = append(offenders, rel+" imports "+importPath)
			}
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("client-facing projection files must not expose runtime-owned types:\n%s", strings.Join(offenders, "\n"))
	}
}
