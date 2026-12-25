package runtime

import (
	"context"
	"encoding/gob"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
	"github.com/ycvk/acorn/tools"
)

func compactText(value string, limit int) string {
	trimmed := strings.TrimSpace(value)
	runes := []rune(trimmed)
	if len(runes) <= limit {
		return trimmed
	}
	return string(runes[:limit]) + "..."
}

var registerOnce sync.Once

func RegisterTypes() {
	registerOnce.Do(func() {
		gob.Register(toolApprovalState{})
		gob.Register(eventMark(0))
	})
}

// RuntimeStore is the store contract required by the runtime.
// It composes session persistence with sub-runs, artifact and OAuth token
// storage.
type RuntimeStore interface {
	core.SessionStore
	core.SubRunStore
	core.ArtifactStore
}

// SkillLibrary reads the skills in use, puts their files where the agent
// runs them and has their MCP servers run there.
type SkillLibrary interface {
	Scan(ctx context.Context) (*skills.ScanResult, error)
	Sync(ctx context.Context, host skills.PackageHost, snapshot skills.Snapshot) (string, error)
	Serve(ctx context.Context, host skills.ServerHost, snapshot skills.Snapshot) (skills.Snapshot, error)
}

// SkillServerHost runs the MCP servers skill packages declare and opens a
// session with each one inside the process.
type SkillServerHost interface {
	skills.ServerHost
	MCPTransport(name string) (mcp.Transport, error)
}

type RuntimeDeps struct {
	Config          *config.Config
	Store           RuntimeStore
	Skills          SkillLibrary
	SkillPackages   skills.PackageHost
	SkillServers    SkillServerHost
	ArtifactService core.ArtifactService
	ToolRegistry    core.ToolRegistry
	Sources         core.SourceStore
	History         ThreadHistory
	Files           core.ThreadFiles
	Uploads         UploadHost
	HostTools       tools.HostToolsConfig
	// SubRunScratch is where sub-runs get their scratch directories, one
	// per run. LocalDir is the directory Acorn keeps the agent's own files
	// in, where files writes without asking, as in the thread's directory.
	SubRunScratch string
	LocalDir      string
	// Reviewer judges calls the approval rules leave open; nil turns review off.
	Reviewer ActionReviewer
	// Describer writes the owner-facing summary of calls the owner decides on.
	Describer ApprovalDescriber
	Clock     func() time.Time
	// Settings gives each run the owner's time zone and approval rules.
	Settings core.RunSettingsReader
	// Extension is what the product adds to every run.
	Extension Extension
	// Agents runs the turns of threads opened with an agent; without it such
	// threads cannot run.
	Agents core.AgentRunner
	// AgentMCP supplies per-turn HTTP MCP servers for agent threads; nil mounts none.
	AgentMCP core.AgentMCPProvider
	// AgentSettings gives agent turns the session's model and permission
	// mode; nil leaves the agent's own.
	AgentSettings core.AgentSettingsProvider
	// AgentPermissions decides calls agents ask permission for before the
	// owner is asked; nil asks the owner about every one.
	AgentPermissions core.AgentPermissionPolicy
}
