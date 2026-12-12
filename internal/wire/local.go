package wire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/local"
	"github.com/ycvk/acorn/internal/tools"
	"github.com/ycvk/acorn/internal/webaccess"
)

// localDirName is the directory under storage_dir where the host keeps its
// own files.
const localDirName = "local"

// openLocal opens the host that runs the agent's commands and files on this
// computer, without the variables the config's secrets name in their
// environment. The MCP servers of skill packages log to servers.log in its
// directory; the caller closes the host, then the log.
func openLocal(cfg *config.Config) (*local.Host, *os.File, error) {
	dir := filepath.Join(cfg.Runtime.StorageDir, localDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("local directory: %w", err)
	}
	log, err := os.OpenFile(filepath.Join(dir, "servers.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open the package servers' log: %w", err)
	}
	host, err := local.New(local.Config{Dir: dir, HiddenEnv: cfg.SecretEnv, Chromium: cfg.Runtime.Chromium, Supervisor: local.NewSupervisor(log)})
	if err != nil {
		return nil, nil, errors.Join(err, log.Close())
	}
	return host, log, nil
}

// threadWorkDir returns the directory the current thread's relative paths
// resolve in: the thread's own, or the agent's when it has none.
func threadWorkDir(sessions core.SessionStore, bridge core.ToolCallContextBridge, host *local.Host) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		session, err := sessions.LoadSession(ctx, bridge.CurrentSessionID(ctx))
		if err != nil {
			return "", fmt.Errorf("the current thread: %w", err)
		}
		if session.WorkDir != "" {
			return session.WorkDir, nil
		}
		return host.Home(), nil
	}
}

// buildWorkstationTools connects the shell, job, files and send_file tools to
// the host; send_file keeps the files it sends in files.
func buildWorkstationTools(cfg *config.Config, host *local.Host, files core.ThreadFiles, bridge core.ToolCallContextBridge) tools.WorkstationToolsConfig {
	return tools.WorkstationToolsConfig{
		Service:        host,
		WorkDir:        host.Home(),
		Files:          files,
		Context:        bridge,
		MaxOutputBytes: local.CommandOutputBytes,
		MaxSendBytes:   cfg.Files.MaxSendBytes(),
	}
}

// policyRenderer checks a watch target against the shared URL policy before
// the host's browser renders it under the same policy.
type policyRenderer struct {
	policy   webaccess.URLPolicy
	renderer *local.Host
}

func (r policyRenderer) RenderHTML(ctx context.Context, target string) (string, error) {
	if _, err := r.policy.Validate(ctx, target); err != nil {
		return "", err
	}
	return r.renderer.RenderHTML(ctx, target, r.policy.AllowPrivateNetworks)
}

// LocalStatus is what acorn doctor reports about running the agent's
// commands on this computer: the host's directory, the browser that renders
// pages for watches, and whether bsk has a browser connected.
type LocalStatus struct {
	Dir      string         `json:"dir"`
	Chromium string         `json:"chromium,omitempty"`
	Browser  *BrowserStatus `json:"browser,omitempty"`
}

// BrowserStatus reports whether a browser is connected to the bsk daemon.
type BrowserStatus struct {
	State     string   `json:"state"`
	Connected []string `json:"connected,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func parseBrowserStatus(out string) BrowserStatus {
	var status struct {
		Browsers []struct {
			InstanceID string `json:"instance_id"`
		} `json:"browsers"`
	}
	if err := json.Unmarshal([]byte(out), &status); err != nil {
		return BrowserStatus{State: "error", Error: "bsk status: " + strings.TrimSpace(out)}
	}
	result := BrowserStatus{State: "waiting"}
	for _, b := range status.Browsers {
		result.State = "connected"
		result.Connected = append(result.Connected, b.InstanceID)
	}
	return result
}

// LocalStatus reports the host and asks bsk for its browsers.
func (c *Container) LocalStatus(ctx context.Context) LocalStatus {
	result := LocalStatus{Dir: c.local.Dir(), Chromium: c.cfg.Runtime.Chromium}
	// bsk status waits several seconds while no browser is connected.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	browser, err := c.local.Exec(ctx, local.ExecRequest{Command: "bsk status --json", TimeoutSeconds: 25, MaxOutputBytes: 16384})
	if err != nil {
		result.Browser = &BrowserStatus{State: "error", Error: err.Error()}
		return result
	}
	browserStatus := parseBrowserStatus(browser.Stdout + browser.Stderr)
	result.Browser = &browserStatus
	return result
}
