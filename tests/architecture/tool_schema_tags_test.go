package architecture_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The jsonschema tag splits on commas, so a description written as
// jsonschema:"description=a, b" reaches the model as "a". Descriptions must use
// the jsonschema_description tag, which keeps the whole text.
var descriptionInJSONSchemaTag = regexp.MustCompile(`jsonschema:"[^"]*description=`)

func TestToolParameterDescriptionsUseDedicatedTag(t *testing.T) {
	var violations []string
	for _, file := range moduleFiles(t) {
		if file.test {
			continue
		}
		data, err := os.ReadFile(filepath.Join(moduleRoot, file.path))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if descriptionInJSONSchemaTag.MatchString(line) {
				violations = append(violations, fmt.Sprintf("%s:%d", file.path, i+1))
			}
		}
	}
	if len(violations) > 0 {
		t.Fatalf("use jsonschema_description for parameter descriptions:\n%s", strings.Join(violations, "\n"))
	}
}
