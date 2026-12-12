package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	kernel "github.com/ycvk/acorn/internal/config"
)

// Config is the kernel's config with the personal agent's sections: the
// memory's embeddings, the watches and the backups. One file holds both and
// is parsed once.
type Config struct {
	kernel.Config `yaml:",inline"`

	Memory MemoryConfig `yaml:"memory"`
	Watch  WatchConfig  `yaml:"watch"`
	Backup BackupConfig `yaml:"backup"`
}

// BackupConfig is where acorn backup writes snapshots and how many it keeps.
// An empty Dir turns backups off.
type BackupConfig struct {
	Dir  string `yaml:"dir"`
	Keep int    `yaml:"keep"`
}

// defaultStorageDir is where the data lives when the config names no
// storage_dir.
const defaultStorageDir = "~/.acorn"

// DefaultConfig returns the kernel's defaults with the agent's.
func DefaultConfig() *Config {
	cfg := &Config{
		Config: *kernel.DefaultConfig(),
		Memory: MemoryConfig{Embedding: MemoryEmbeddingConfig{BaseURL: "https://api.voyageai.com/v1", APIKey: "${VOYAGE_API_KEY}", Model: "voyage-4", Dimensions: 1024}},
		Backup: BackupConfig{Keep: 14},
	}
	cfg.Runtime.StorageDir = defaultStorageDir
	return cfg
}

// Load reads the config file at path. A missing file is reported with the
// command that writes one.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	absPath, err := kernel.Decode(path, cfg)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w — run 'acorn init -c %s' to create one (or pass -c <path> to point elsewhere)", err, absPath)
	}
	if err != nil {
		return nil, err
	}
	cfg.ExpandSecrets(&cfg.Memory.Embedding.APIKey, &cfg.Watch.GitHubToken)
	if err := cfg.ResolvePaths(absPath); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Backup.Dir) != "" {
		if cfg.Backup.Dir, err = kernel.ResolveDir(cfg.ConfigDir, cfg.Backup.Dir); err != nil {
			return nil, err
		}
	}
	if err := cfg.ValidateBase(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ValidateBase checks the kernel's sections, then the agent's.
func (c *Config) ValidateBase() error {
	if err := c.Config.ValidateBase(); err != nil {
		return err
	}
	if c.Backup.Dir != "" && c.Backup.Keep < 1 {
		return errors.New("backup.keep must be >= 1")
	}
	if err := c.validateMemory(); err != nil {
		return err
	}
	return c.validateWatch()
}

// ValidateExecutionReady checks what runs and the memory need: the kernel's
// model and the embedding key.
func (c *Config) ValidateExecutionReady() error {
	if err := c.ValidateBase(); err != nil {
		return err
	}
	if err := c.Config.ValidateExecutionReady(); err != nil {
		return err
	}
	if strings.TrimSpace(c.Memory.Embedding.APIKey) == "" || strings.Contains(c.Memory.Embedding.APIKey, "${") {
		return errors.New("memory.embedding.api_key is required; set VOYAGE_API_KEY")
	}
	return nil
}
