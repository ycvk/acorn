package config

import (
	"testing"
)

// testConfig is the kernel's defaults with a storage directory, which the
// kernel leaves to the product.
func testConfig() *Config {
	cfg := DefaultConfig()
	cfg.Runtime.StorageDir = "/srv/acorn"
	return cfg
}

func TestDefaultConfigValues(t *testing.T) {
	cfg := DefaultConfig()

	tests := []struct {
		name string
		got  any
		want any
	}{
		{"web_access.allow_private_networks", cfg.WebAccess.AllowPrivateNetworks, false},
		{"web_access.search.provider", cfg.WebAccess.Search.Provider, "exa"},
		{"runtime.storage_dir", cfg.Runtime.StorageDir, ""},
		{"files.max_upload_mib", cfg.Files.MaxUploadMiB, 50},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.got != tt.want {
				t.Fatalf("%s = %v, want %v", tt.name, tt.got, tt.want)
			}
		})
	}
}
