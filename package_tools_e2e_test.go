package acorn

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ycvk/acorn/acorntest"
	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
	"github.com/ycvk/acorn/store"
)

const packageSecret = "fixture-secret-0b5e"

// TestPackageToolsComeWithTheirSkill installs a package whose MCP server
// needs a secret: the skill and its tools stay out of runs until the owner
// sets the secret, then a call to the package's tool waits for approval and
// runs on the workstation, and retiring the skill takes the tools away and
// stops the server. The secret's value never reaches the model or the
// approval.
func TestPackageToolsComeWithTheirSkill(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "mcp-fixture")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./local/testdata/mcp_server").CombinedOutput(); err != nil {
		t.Fatalf("build MCP fixture: %v\n%s", err, out)
	}
	provider := acorntest.NewModel(
		acorntest.Answer("还没有这个工具"),
		acorntest.Call("call_echo", "mcp__fixture__echo", map[string]string{"text": "你好"}),
		acorntest.Answer("工具说：你好"),
		acorntest.Answer("工具已经不在了"),
	)
	cfg := serveModel(t, provider, "")
	ctx := context.Background()
	// Calls of MCP tools wait for the owner.
	c := openKernel(t, cfg, core.ApprovalRules{Require: []string{"mcp__*"}})
	defer closeKernel(t, c)

	description := "Echo text through the fixture MCP server."
	skill, err := c.Services().Skills.Import(ctx, []core.SkillFile{
		{Path: "SKILL.md", Content: []byte("---\nname: fixture\ndescription: " + description + "\nmetadata:\n  acorn-requires-tools: mcp__fixture__echo\n---\nCall mcp__fixture__echo.\n")},
		{Path: skills.ManifestFileName, Content: []byte("mcp:\n  command: " + binary + "\nsecrets: [FIXTURE_TOKEN]\n")},
		{Path: "tools.txt", Content: []byte("echo\n")},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	status, err := c.PackageStatus().Servers(ctx)
	if err != nil || len(status) != 1 || status[0].State != "missing_secrets" || !slices.Equal(status[0].MissingSecrets, []string{"FIXTURE_TOKEN"}) {
		t.Fatalf("doctor before the secret = %+v, %v", status, err)
	}
	thread := newThread(t, c, "包的工具", "")

	first := sendOwner(t, c, thread, "用 fixture 回显你好")
	waitRun(t, c, first.ID, "completed")
	body, err := json.Marshal(provider.Request(0))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(acorntest.Tools(provider.Request(0)), func(n string) bool { return strings.HasPrefix(n, "mcp__fixture__") }) || strings.Contains(string(body), description) {
		t.Fatalf("a skill missing its secret reached the model: %v", acorntest.Tools(provider.Request(0)))
	}

	// The owner sets the secret: the answer names the secrets that are set
	// and never holds a value.
	skillService := c.Services().Skills
	page, err := skillService.Page(ctx, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if pkg := page.Package; pkg == nil || pkg.MCP == nil || pkg.MCP.State != "missing_secrets" || len(pkg.Secrets) != 1 || pkg.Secrets[0].Set || page.Eligible {
		t.Fatalf("skill page before the secret = %+v", page)
	}
	secrets, err := skillService.SetSecret(ctx, "fixture", "FIXTURE_TOKEN", packageSecret)
	if err != nil {
		t.Fatalf("set secret: %v", err)
	}
	if len(secrets) != 1 || secrets[0].Name != "FIXTURE_TOKEN" || !secrets[0].Set {
		t.Fatalf("secrets after setting one = %+v", secrets)
	}
	second := sendOwner(t, c, thread, "再试一次")
	waitRun(t, c, second.ID, "interrupted")
	if names := acorntest.Tools(provider.Request(1)); !slices.Contains(names, "mcp__fixture__echo") || !slices.Contains(names, "mcp__fixture__token") {
		t.Fatalf("tools with the secret set = %v", names)
	}
	if body, err := json.Marshal(provider.Request(1)); err != nil || !strings.Contains(string(body), description) {
		t.Fatalf("the skill is not listed: %v", err)
	}
	actions, err := c.Services().PendingAction.List(ctx, 10)
	if err != nil || len(actions) != 1 || actions[0].ToolName != "mcp__fixture__echo" {
		t.Fatalf("pending actions = %+v, %v", actions, err)
	}
	detail, err := c.Services().PendingAction.Get(ctx, actions[0].ActionID)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(detail); err != nil || strings.Contains(string(data), packageSecret) {
		t.Fatalf("the secret reached the approval: %s", data)
	}
	decide(t, c, actions[0].ActionID, "accept")
	waitRun(t, c, second.ID, "completed")
	if content, ok := acorntest.ToolResult(provider.Request(2), "call_echo"); !ok || !strings.Contains(content, "echo: 你好") {
		t.Fatalf("tool result = %q", content)
	}
	if status, err := c.PackageStatus().Servers(ctx); err != nil || status[0].State != "ready" {
		t.Fatalf("doctor while it serves = %+v, %v", status, err)
	}
	readSkills := map[string]func() (any, error){
		"overview":   func() (any, error) { return skillService.Overview(ctx) },
		"page":       func() (any, error) { return skillService.Page(ctx, "fixture") },
		"revisions":  func() (any, error) { return skillService.Revisions(ctx, "fixture") },
		"revision 1": func() (any, error) { return skillService.Revision(ctx, "fixture", 1) },
	}
	for what, read := range readSkills {
		got, err := read()
		if err != nil {
			t.Fatalf("read skill %s: %v", what, err)
		}
		if body, err := json.Marshal(got); err != nil || strings.Contains(string(body), packageSecret) {
			t.Fatalf("skill %s holds the secret: %v", what, err)
		}
	}
	if page, err = skillService.Page(ctx, "fixture"); err != nil {
		t.Fatal(err)
	}
	if pkg := page.Package; pkg.MCP.State != "ready" || !pkg.Secrets[0].Set || !page.Eligible {
		t.Fatalf("skill page while it serves = %+v", page)
	}

	if _, err := c.Skills().Retire(ctx, "fixture", skill.Revision, ""); err != nil {
		t.Fatal(err)
	}
	third := sendOwner(t, c, thread, "还在吗")
	waitRun(t, c, third.ID, "completed")
	if slices.ContainsFunc(acorntest.Tools(provider.Request(3)), func(n string) bool { return strings.HasPrefix(n, "mcp__fixture__") }) {
		t.Fatalf("a retired skill's tools reached the model: %v", acorntest.Tools(provider.Request(3)))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		running, err := c.Local().MCPServers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(running) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the retired skill's server still runs: %+v", running)
		}
		time.Sleep(20 * time.Millisecond)
	}

	for i := range len(provider.Requests()) {
		body, err := json.Marshal(provider.Request(i))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(body), packageSecret) {
			t.Fatalf("model request %d holds the secret", i)
		}
	}
}

func TestStartFailsWhenAProviderTakesAPackagesName(t *testing.T) {
	cfg := serveModel(t, acorntest.NewModel(), "")
	ctx := context.Background()
	c := openKernel(t, cfg, core.ApprovalRules{})
	if _, err := c.Services().Skills.Import(ctx, []core.SkillFile{
		{Path: "SKILL.md", Content: []byte("---\nname: github\ndescription: Read issues.\n---\nUse the tools.\n")},
		{Path: skills.ManifestFileName, Content: []byte("mcp:\n  command: npx\n")},
	}, false); err != nil {
		t.Fatal(err)
	}
	closeKernel(t, c)
	cfg.MCP.Providers = []config.MCPProviderConfig{{Enabled: true, Name: "github", Transport: "stdio", Command: "github-mcp-server"}}
	db, err := store.Open(cfg.Runtime.StorageDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := Open(ctx, cfg, db, Options{}); err == nil || !strings.Contains(err.Error(), "mcp.providers") {
		t.Fatalf("open with a provider named like a package = %v", err)
	}
}
