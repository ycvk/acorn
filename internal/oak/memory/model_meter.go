package memory

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	einomodel "github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// Meter accounts for every call of model, including retries, in the current
// run's budget as operation, reserving the output its options allow. The
// native protocol is preserved.
func (e *Engine) Meter(operation string, model einomodel.AgenticModel) einomodel.AgenticModel {
	return &meteredModel{AgenticModel: model, engine: e, operation: operation}
}

type meteredModel struct {
	einomodel.AgenticModel
	engine    *Engine
	operation string
}

func (m *meteredModel) Generate(ctx context.Context, messages []*schema.AgenticMessage, options ...einomodel.Option) (*schema.AgenticMessage, error) {
	data, err := json.Marshal(messages)
	if err != nil {
		return nil, err
	}
	n, err := m.engine.cfg.Count(ctx, string(data))
	if err != nil {
		return nil, err
	}
	var maxOutput int
	if limit := einomodel.GetCommonOptions(nil, options...).MaxTokens; limit != nil {
		maxOutput = *limit
	}
	usage, err := m.engine.reserve(ctx, m.operation, m.engine.cfg.ModelName, n, maxOutput)
	if err != nil {
		return nil, err
	}
	reply, callErr := m.AgenticModel.Generate(ctx, messages, options...)
	if callErr == nil && reply != nil {
		if reply.ResponseMeta != nil && reply.ResponseMeta.TokenUsage != nil {
			u := reply.ResponseMeta.TokenUsage
			usage.InputTokens = u.PromptTokens
			usage.OutputTokens = u.CompletionTokens
			usage.Reported = true
		} else {
			var text strings.Builder
			for _, block := range reply.ContentBlocks {
				if block.AssistantGenText != nil {
					text.WriteString(block.AssistantGenText.Text)
				}
			}
			usage.OutputTokens, err = m.engine.cfg.Count(ctx, text.String())
			if err != nil {
				return nil, err
			}
		}
	}
	return reply, errors.Join(callErr, m.engine.cfg.Store.RecordMemoryUsage(context.WithoutCancel(ctx), usage))
}
