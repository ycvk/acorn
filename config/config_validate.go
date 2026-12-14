package config

import (
	"errors"
	"fmt"
	"strings"
)

func (c *Config) ValidateBase() error {
	if strings.TrimSpace(c.Runtime.StorageDir) == "" {
		return errors.New("runtime.storage_dir is required")
	}
	if err := c.validateWebAccessBase(); err != nil {
		return err
	}
	if err := c.validateFiles(); err != nil {
		return err
	}
	if err := c.validateReview(); err != nil {
		return err
	}
	if err := c.validateAgents(); err != nil {
		return err
	}
	return c.validateMCP()
}

func (c *Config) ValidateExecutionReady() error {
	if err := c.ValidateBase(); err != nil {
		return err
	}
	if err := c.validateProviders(); err != nil {
		return err
	}
	_, err := c.InputTokenBudget()
	return err
}

func (c *Config) validateWebAccessBase() error {
	switch provider := strings.TrimSpace(c.WebAccess.Search.Provider); provider {
	case "exa":
	default:
		return fmt.Errorf("web_access.search.provider must be exa, got %q", provider)
	}
	return nil
}
