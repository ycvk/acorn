package wire

import (
	"context"
	"strings"
	"testing"

	"github.com/ycvk/acorn/internal/api"

	oakconfig "github.com/ycvk/acorn/internal/oak/config"
)

func TestMemoryReadinessKeepsOperatorContainerAvailable(t *testing.T) {
	for _, name := range []string{"missing embedding key", "unconfigured provider"} {
		t.Run(name, func(t *testing.T) {
			cfg := oakconfig.DefaultConfig()
			cfg.Runtime.StorageDir = t.TempDir()
			cfg.Providers[0].APIKey = "model-test"
			cfg.Memory.Embedding.APIKey = ""
			expected := "memory.embedding.api_key"
			if name == "unconfigured provider" {
				cfg.Providers = nil
				expected = "provider"
			}
			ctx := context.Background()
			container, err := NewContainer(ctx, cfg, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer container.Close()
			if err := cfg.ValidateExecutionReady(); err == nil || !strings.Contains(err.Error(), expected) {
				t.Fatalf("readiness %v", err)
			}
			if readiness := container.Capabilities().Snapshot(ctx, api.CapabilitySnapshotOptions{}).RuntimeReadiness; readiness.Status != api.RuntimeReadinessBlocked || !strings.Contains(readiness.Reason, expected) {
				t.Fatalf("runtime readiness = %+v", readiness)
			}
			if _, err := container.MemoryStatus(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := container.KnowledgeStatus(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}
