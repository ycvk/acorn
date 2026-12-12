package config

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Load reads a config file that holds the kernel's sections only.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	absPath, err := Decode(path, cfg)
	if err != nil {
		return nil, err
	}
	cfg.ExpandSecrets()
	if err := cfg.ResolvePaths(absPath); err != nil {
		return nil, err
	}
	if err := cfg.ValidateBase(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// Decode reads the config file at path into into, a struct that has the
// kernel's Config inline, and returns the file's absolute path. A field the
// struct does not have fails the decode with its name and line. A missing
// file is reported with its path and wraps os.ErrNotExist; the absolute path
// is returned with that error too.
func Decode(path string, into any) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("config path is required")
	}
	path, err := expandHome(path)
	if err != nil {
		return "", err
	}

	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve config path: %w", err)
	}

	raw, err := os.ReadFile(absPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return absPath, fmt.Errorf("config file not found at %s: %w", absPath, err)
		}
		return "", fmt.Errorf("read config %s: %w", absPath, err)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(into); err != nil {
		// KnownFields(true) reports unknown/misspelled keys as a *yaml.TypeError
		// whose Errors carry "line N: field X not found in type ...". Surface
		// those (with the file path) instead of a single opaque wrapped error so
		// a typo points straight at the offending field and line.
		var typeErr *yaml.TypeError
		if errors.As(err, &typeErr) && len(typeErr.Errors) > 0 {
			return "", fmt.Errorf("parse config %s: %s", absPath, strings.Join(typeErr.Errors, "; "))
		}
		return "", fmt.Errorf("parse config %s: %w", absPath, err)
	}
	return absPath, nil
}

// ExpandSecrets expands the environment variables the kernel's secret fields
// and the product's extra ones refer to, and records their names in
// SecretEnv.
func (c *Config) ExpandSecrets(extra ...*string) {
	named := map[string]bool{}
	expand := func(value string) string {
		return os.Expand(value, func(name string) string {
			named[name] = true
			return os.Getenv(name)
		})
	}
	for i := range c.Providers {
		c.Providers[i].APIKey = expand(c.Providers[i].APIKey)
	}
	for _, provider := range c.MCP.Providers {
		for name, value := range provider.Env {
			provider.Env[name] = expand(value)
		}
	}
	c.WebAccess.Search.APIKey = expand(c.WebAccess.Search.APIKey)
	c.Review.APIKey = expand(c.Review.APIKey)
	for _, field := range extra {
		*field = expand(*field)
	}
	c.SecretEnv = slices.Sorted(maps.Keys(named))
}

// ResolvePaths records where the config file is and resolves the kernel's
// directories and executables against its directory.
func (c *Config) ResolvePaths(configPath string) error {
	c.ConfigPath = configPath
	c.ConfigDir = filepath.Dir(configPath)
	var err error
	if strings.TrimSpace(c.Runtime.StorageDir) != "" {
		if c.Runtime.StorageDir, err = ResolveDir(c.ConfigDir, c.Runtime.StorageDir); err != nil {
			return err
		}
	}
	if c.Runtime.Chromium, err = resolveExecutable(c.ConfigDir, c.Runtime.Chromium); err != nil {
		return err
	}
	for i := range c.MCP.Providers {
		provider := &c.MCP.Providers[i]
		if provider.WorkDir, err = ResolveDir(c.ConfigDir, provider.WorkDir); err != nil {
			return err
		}
		if provider.Command, err = resolveExecutable(c.ConfigDir, provider.Command); err != nil {
			return err
		}
		provider.Transport = strings.TrimSpace(provider.Transport)
	}
	return nil
}

// ResolveDir expands ~ in value and resolves a relative value against
// configDir; an empty value is configDir.
func ResolveDir(configDir, value string) (string, error) {
	value, err := expandHome(value)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(value) == "" {
		return configDir, nil
	}
	if filepath.IsAbs(value) {
		return value, nil
	}
	return filepath.Clean(filepath.Join(configDir, value)), nil
}

// expandHome expands a bare ~ or a leading ~/ to the user's home directory.
// Paths like ~user/ are left unchanged.
func expandHome(path string) (string, error) {
	if len(path) == 0 || path[0] != '~' {
		return path, nil
	}
	if len(path) == 1 || path[1] == '/' || path[1] == os.PathSeparator {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand ~ in %q: %w", path, err)
		}
		if len(path) == 1 {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

func resolveExecutable(configDir, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	if filepath.IsAbs(trimmed) || strings.ContainsRune(trimmed, os.PathSeparator) {
		return ResolveDir(configDir, trimmed)
	}
	return trimmed, nil
}
