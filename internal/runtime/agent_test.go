package runtime

import (
	"context"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/eino/adk"
	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/skills"
)

type namedTool struct{ name string }

func (t namedTool) Info(context.Context) (*schema.ToolInfo, error) {
	return &schema.ToolInfo{Name: t.name, Desc: t.name}, nil
}

func (t namedTool) InvokableRun(context.Context, string, ...einotool.Option) (string, error) {
	return t.name, nil
}

func TestBuildAgentHandlersOrder(t *testing.T) {
	deps := handlerTestDeps(config.DefaultConfig())
	req := agentRunnerRequest{RunID: "run_1", ChatModel: &scriptedModel{}, Skills: &skills.Snapshot{}, Instruction: "Operating rules:", Memory: &runMemory{}, Settings: core.RunSettings{Location: time.UTC}, Reports: newSubRunReportMiddleware(nil, nil, &runMemory{}, "run_1")}

	handlers, err := buildAgentHandlers(context.Background(), deps, req)
	if err != nil {
		t.Fatalf("handlers: %v", err)
	}
	want := []string{"memoryVisibilityMiddleware", "interjectionMiddleware", "subRunReportMiddleware", "patchtoolcalls", "summarization", "reduction", "skill", "contextMiddleware", "approvalMiddleware", "toolErrorMiddleware"}
	if got := handlerKinds(handlers); !slices.Equal(got, want) {
		t.Fatalf("handlers = %v, want %v", got, want)
	}
}

// A sub-run keeps the context handlers, skills, approval and tool errors,
// with approval refusing what would wait for the owner.
func TestBuildSubRunHandlersOrder(t *testing.T) {
	deps := handlerTestDeps(config.DefaultConfig())
	req := subRunRunnerRequest{ChatModel: &scriptedModel{}, Skills: &skills.Snapshot{}, Rules: core.ApprovalRules{Block: []string{"files"}}}
	handlers, err := buildSubRunHandlers(context.Background(), deps, req)
	if err != nil {
		t.Fatalf("handlers: %v", err)
	}
	want := []string{"patchtoolcalls", "summarization", "reduction", "skill", "approvalMiddleware", "toolErrorMiddleware"}
	if got := handlerKinds(handlers); !slices.Equal(got, want) {
		t.Fatalf("sub-run handlers = %v, want %v", got, want)
	}
	if approval := handlers[4].(*approvalMiddleware); !approval.subRun || !slices.Equal(approval.rules.Block, []string{"files"}) {
		t.Fatalf("sub-run approval = %+v", approval)
	}
}

// handlerKinds names Acorn handlers by type and Eino handlers by package.
func handlerKinds(handlers []adk.TypedChatModelAgentMiddleware[*schema.AgenticMessage]) []string {
	kinds := make([]string, len(handlers))
	for i, h := range handlers {
		typ := reflect.TypeOf(h).Elem()
		if typ.PkgPath() == reflect.TypeFor[approvalMiddleware]().PkgPath() {
			kinds[i] = typ.Name()
		} else {
			kinds[i] = path.Base(typ.PkgPath())
		}
	}
	return kinds
}

func TestBuildAgentHandlersRejectsBadApprovalPattern(t *testing.T) {
	deps := handlerTestDeps(config.DefaultConfig())
	owner := core.RunSettings{Location: time.UTC, Approval: core.ApprovalRules{Require: []string{"["}}}
	_, err := buildAgentHandlers(context.Background(), deps, agentRunnerRequest{ChatModel: &scriptedModel{}, Skills: &skills.Snapshot{}, Memory: &runMemory{}, Settings: owner, Reports: newSubRunReportMiddleware(nil, nil, &runMemory{}, "run_1")})
	if err == nil || !strings.Contains(err.Error(), "approval pattern") {
		t.Fatalf("malformed approval pattern err = %v", err)
	}
}

func handlerTestDeps(cfg *config.Config) RuntimeDeps {
	return RuntimeDeps{
		Config:    cfg,
		Store:     approvalHandlersStore{},
		Describer: describedCalls{},
		Clock:     time.Now,
		Settings:  fixedRunSettings{Location: time.UTC},
	}
}

// approvalHandlersStore satisfies RuntimeStore for handler assembly; no
// method is called while building handlers.
type approvalHandlersStore struct {
	RuntimeStore
}

var _ adk.TypedChatModelAgentMiddleware[*schema.AgenticMessage] = (*approvalMiddleware)(nil)

// fixedRunSettings reads the same run settings every time.
type fixedRunSettings core.RunSettings

func (s fixedRunSettings) RunSettings(context.Context) (core.RunSettings, error) {
	return core.RunSettings(s), nil
}
