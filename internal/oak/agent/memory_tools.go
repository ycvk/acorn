package agent

import (
	"context"
	"errors"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"
	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/memory"
	"github.com/ycvk/acorn/internal/tools"
)

type MemoryService interface {
	Recall(context.Context, domain.MemoryQuery) (domain.MemoryRecall, error)
	Keep(context.Context, string, memory.WriteInput) (domain.MemoryRecord, error)
	Think(context.Context, string, string, memory.WriteInput) (domain.MemoryRecord, error)
	Correct(context.Context, string, memory.CorrectInput) (domain.MemoryRecord, error)
	Forget(context.Context, string, domain.MemoryForget) (core.MemoryForgotten, error)
	Read(context.Context, memory.ReadInput) (memory.ReadPage, error)
	Concern(context.Context, string, string, memory.ConcernInput) ([]domain.MemoryConcern, error)
}

type PresenceToolDeps struct {
	Store         domain.CommitmentStore
	Memory        MemoryService
	Context       core.ToolCallContextBridge
	Clock         func() time.Time
	Settings      domain.SettingsReader
	ForgetBarrier func(context.Context, core.MemoryExclusion, string) error
}

func buildKeepTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("keep", "Persist a fact immediately when the owner explicitly asks to remember it, citing the current owner source and exact words.", func(ctx context.Context, in memory.WriteInput) (domain.MemoryRecord, error) {
		return deps.Memory.Keep(ctx, deps.Context.CurrentRunID(ctx), in)
	})
}

func buildThinkTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("think", "Record a sourced thought or open question of your own.", func(ctx context.Context, in memory.WriteInput) (domain.MemoryRecord, error) {
		return deps.Memory.Think(ctx, deps.Context.CurrentRunID(ctx), deps.Context.CurrentSessionID(ctx), in)
	})
}

func buildRecallTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("recall", "Find sourced memories by meaning, words, related events and time. mode=current/history; depth=standard/deep. Results report unprocessed sources; use memory_read to inspect evidence.", func(ctx context.Context, in domain.MemoryQuery) (domain.MemoryRecall, error) {
		return deps.Memory.Recall(ctx, in)
	})
}

func buildMemoryReadTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("memory_read", "Expand a fact, insight or thought: its evidence, revisions and related records. Continue through source text with next_cursor. Concerns are not memories here; concern list shows them.", func(ctx context.Context, in memory.ReadInput) (memory.ReadPage, error) {
		return deps.Memory.Read(ctx, in)
	})
}

func buildMemoryCorrectTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("memory_correct", "Correct a fact using the current owner's explicit correction, exact quote and the target revision. Previous validity remains available to historical recall.", func(ctx context.Context, in memory.CorrectInput) (domain.MemoryRecord, error) {
		return deps.Memory.Correct(ctx, deps.Context.CurrentRunID(ctx), in)
	})
}

func buildMemoryForgetTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("memory_forget", "Exclude identified memories from future agent use. Requires the current owner's request source. Fact IDs exclude their supporting fragments; inference IDs withdraw the inference while preserving its underlying facts. source_ids exclude whole sources. Resolve ambiguous scope with the owner first.", func(ctx context.Context, in domain.MemoryForget) (core.MemoryForgetResult, error) {
		runID := deps.Context.CurrentRunID(ctx)
		forgotten, err := deps.Memory.Forget(ctx, runID, in)
		if err != nil {
			return core.MemoryForgetResult{}, err
		}
		if err := deps.ForgetBarrier(ctx, forgotten.Exclusion, runID); err != nil {
			return core.MemoryForgetResult{}, err
		}
		return core.MemoryForgetResult{Version: forgotten.Exclusion.Epoch, RecordIDs: forgotten.RecordIDs, SourceIDs: forgotten.SourceIDs, Scope: "Excluded from future agent memory and context. Original chat and knowledge files remain in their owning stores."}, nil
	})
}

func buildConcernTool(deps PresenceToolDeps) (einotool.BaseTool, error) {
	return tools.LocalTool("concern", "Track a continuing matter or open issue that idle thought keeps advancing over the coming days. List before creating a related concern; update with its revision, a reason and a source from this run, and the title and record links you leave out stay as they are. When the owner asks you to make something over the coming days, give the concern an outcome; for work you go on with right away over several runs in this conversation, set a goal instead. When the owner asks something whose answer may change, create it with question to watch it for them. Resolve when supported by owner confirmation or observed results; a concern with an outcome is resolved only by the owner's confirmation, cited as source.", func(ctx context.Context, in memory.ConcernInput) ([]domain.MemoryConcern, error) {
		if in.Action == "create" && in.Question {
			current, err := deps.Settings.Settings(ctx)
			if err != nil {
				return nil, err
			}
			if len(current.Wander) == 0 {
				return nil, errors.New("concern: watched questions are checked at the idle thought times, and the owner has set none (thinking.wander_at); this question is not watched, so do not tell the owner it is")
			}
		}
		return deps.Memory.Concern(ctx, deps.Context.CurrentRunID(ctx), deps.Context.CurrentSessionID(ctx), in)
	})
}
