package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ycvk/acorn/core"
)

// conversationEvents picks the events that the runs of a conversation
// recorded, threadEvents those of a kind.
const (
	conversationEvents = ` FROM events e JOIN runs r ON r.run_id = e.run_id WHERE r.session_id = ?`
	threadEvents       = conversationEvents + ` AND e.kind = ?`
)

// ThreadAgentUsage is what the agent of a conversation reported last. The
// context names its window from the last one the agent reported for the same
// model, which a new process reports only as its first turn ends. An agent
// reports what its session cost so far, so the conversation cost what each
// of its sessions did when it was last heard of. The process that starts a
// session records that it resumes none.
func (s *Store) ThreadAgentUsage(ctx context.Context, sessionID string) (core.ThreadAgentUsage, error) {
	usage, err := s.threadAgentUsage(ctx, sessionID)
	if err != nil {
		return core.ThreadAgentUsage{}, fmt.Errorf("agent usage of %s: %w", sessionID, err)
	}
	return usage, nil
}

func (s *Store) threadAgentUsage(ctx context.Context, sessionID string) (core.ThreadAgentUsage, error) {
	var out core.ThreadAgentUsage
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT e.payload_json`+threadEvents+` ORDER BY e.sequence DESC LIMIT 1`, sessionID, core.EventAgentContext).Scan(&payload)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return out, err
	default:
		out.Context = &core.AgentContext{}
		if err := json.Unmarshal([]byte(payload), out.Context); err != nil {
			return out, fmt.Errorf("%s payload: %w", core.EventAgentContext, err)
		}
	}
	if out.Context != nil && out.Context.Window == 0 {
		err := s.db.QueryRowContext(ctx, `SELECT json_extract(e.payload_json, '$.window')`+threadEvents+`
			AND json_extract(e.payload_json, '$.window') > 0 AND COALESCE(json_extract(e.payload_json, '$.model'), '') = ? ORDER BY e.sequence DESC LIMIT 1`,
			sessionID, core.EventAgentContext, out.Context.Model).Scan(&out.Context.Window)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(json_extract(e.payload_json, '$.cost_usd'), 0), COALESCE(json_extract(e.payload_json, '$.resumed'), 0), e.kind`+conversationEvents+`
		AND e.kind IN (?, ?) ORDER BY e.sequence`, sessionID, core.EventAgentUsage, core.EventAgentProcessStarted)
	if err != nil {
		return out, err
	}
	var last float64
	err = scanRows(rows, func(scan func(...any) error) error {
		var (
			cost    float64
			resumed bool
			kind    string
		)
		if err := scan(&cost, &resumed, &kind); err != nil {
			return err
		}
		if kind == core.EventAgentProcessStarted {
			// A process that resumes no session starts one.
			if !resumed {
				out.CostUSD += last
				last = 0
			}
			return nil
		}
		// So did one whose session costs less than before: it could not
		// resume the thread's.
		if cost < last {
			out.CostUSD += last
		}
		last = cost
		return nil
	})
	out.CostUSD += last
	return out, err
}

// LatestAgentLimits are the rate limits any of agents reported last, in any
// conversation, and when; nil when none did.
func (s *Store) LatestAgentLimits(ctx context.Context, agents []string) (*core.AgentLimits, time.Time, error) {
	placeholders, args := InClause(agents)
	if len(args) == 0 {
		return nil, time.Time{}, nil
	}
	var payload, created string
	err := s.db.QueryRowContext(ctx, `SELECT e.payload_json, e.created_at FROM events e JOIN runs r ON r.run_id = e.run_id JOIN sessions s ON s.session_id = r.session_id
		WHERE e.kind = ? AND s.agent IN (`+placeholders+`) ORDER BY e.created_at DESC, e.sequence DESC LIMIT 1`, append([]any{core.EventAgentRateLimits}, args...)...).Scan(&payload, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("latest agent limits: %w", err)
	}
	var limits core.AgentLimits
	if err := json.Unmarshal([]byte(payload), &limits); err != nil {
		return nil, time.Time{}, fmt.Errorf("%s payload: %w", core.EventAgentRateLimits, err)
	}
	at, err := ParseTimestamp(created, "events.created_at")
	return &limits, at, err
}
