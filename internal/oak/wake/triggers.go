package wake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/presence"
	"github.com/ycvk/acorn/internal/oak/watch"
	"github.com/ycvk/acorn/internal/skills"
)

// TriggerRunner lists the triggers of the skills in use and fires one,
// returning what its command printed.
type TriggerRunner interface {
	Triggers(ctx context.Context) ([]skills.PackageTrigger, error)
	Fire(ctx context.Context, t skills.PackageTrigger) (skills.Output, error)
}

// PanelFeeder replaces the data of the pinned views whose source is a
// trigger with a view_data line it printed.
type PanelFeeder interface {
	Feed(ctx context.Context, source string, data map[string]any) error
}

// dueTrigger is a trigger whose slot has come.
type dueTrigger struct {
	trigger  skills.PackageTrigger
	state    core.TriggerState
	schedule *presence.CronSchedule
}

// firedTrigger is a firing's new events, for delivery.
type firedTrigger struct {
	trigger skills.PackageTrigger
	added   []core.TriggerEvent
}

// fireTriggers keeps the trigger schedules in step with the skills in use,
// fires each due trigger once for its slot, then delivers the new events of
// immediate triggers. Triggers of one skill fire one after another; skills
// fire side by side, so a round waits for the slowest skill.
func (s *Scheduler) fireTriggers(ctx context.Context, now time.Time, settings core.Settings) error {
	due, syncErr := s.syncTriggers(ctx, now, settings.Location)
	if len(due) == 0 {
		return syncErr
	}
	if len(due) > maxChecksPerTick {
		due = due[:maxChecksPerTick]
	}
	bySkill := map[string][]dueTrigger{}
	var skillOrder []string
	for _, d := range due {
		if _, ok := bySkill[d.trigger.Skill]; !ok {
			skillOrder = append(skillOrder, d.trigger.Skill)
		}
		bySkill[d.trigger.Skill] = append(bySkill[d.trigger.Skill], d)
	}
	var (
		mu    sync.Mutex
		errs  = []error{syncErr}
		fired = map[string]firedTrigger{}
		wg    sync.WaitGroup
	)
	for _, skill := range skillOrder {
		wg.Go(func() {
			for _, d := range bySkill[skill] {
				added, err := s.fire(ctx, d, now, settings.Location)
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				}
				if len(added) > 0 {
					fired[d.trigger.ID()] = firedTrigger{trigger: d.trigger, added: added}
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, d := range due {
		f, ok := fired[d.trigger.ID()]
		if !ok || f.trigger.Deliver != skills.DeliverImmediate {
			continue // digest events wait for the briefing
		}
		if err := s.wakeForTrigger(ctx, f.trigger, f.added, now, settings); err != nil {
			errs = append(errs, fmt.Errorf("trigger %s: %w", f.trigger.ID(), err))
		}
	}
	return errors.Join(errs...)
}

// syncTriggers schedules the triggers of the skills in use, drops the
// schedules of triggers no longer in use and returns the due ones whose
// package has all its secrets.
func (s *Scheduler) syncTriggers(ctx context.Context, now time.Time, loc *time.Location) ([]dueTrigger, error) {
	triggers, err := s.triggers.Triggers(ctx)
	if err != nil {
		return nil, fmt.Errorf("list triggers: %w", err)
	}
	states, err := s.cfg.Triggers.ListTriggers(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]core.TriggerState{}
	for _, state := range states {
		byID[state.ID()] = state
	}
	inUse := map[string]bool{}
	var due []dueTrigger
	var errs []error
	for _, t := range triggers {
		inUse[t.ID()] = true
		schedule, err := presence.ParseCron(t.Schedule)
		if err != nil {
			errs = append(errs, fmt.Errorf("trigger %s schedule: %w", t.ID(), err))
			continue
		}
		state, ok := byID[t.ID()]
		if !ok || state.Schedule != t.Schedule {
			next, err := schedule.Next(now.In(loc))
			if err != nil {
				errs = append(errs, fmt.Errorf("trigger %s schedule: %w", t.ID(), err))
				continue
			}
			errs = append(errs, s.cfg.Triggers.PutTrigger(ctx, core.TriggerState{Skill: t.Skill, Name: t.Name, Schedule: t.Schedule, NextAt: next}))
			continue
		}
		if len(t.Missing) == 0 && !state.NextAt.After(now) {
			due = append(due, dueTrigger{trigger: t, state: state, schedule: schedule})
		}
	}
	for id, state := range byID {
		if !inUse[id] {
			errs = append(errs, s.cfg.Triggers.RemoveTrigger(ctx, state.Skill, state.Name))
		}
	}
	slices.SortFunc(due, func(a, b dueTrigger) int { return a.state.NextAt.Compare(b.state.NextAt) })
	return due, errors.Join(errs...)
}

// fire claims a trigger's slot, runs its command, feeds the pinned views
// naming the trigger with its view_data lines, and records the outcome: its
// new events, and any failure with the watches' backoff. A view_data line a
// pinned view rejects is a failure; the events printed with it still count.
// Five failures in a row mark it failing until a run succeeds.
func (s *Scheduler) fire(ctx context.Context, d dueTrigger, now time.Time, loc *time.Location) ([]core.TriggerEvent, error) {
	id := d.trigger.ID()
	next, err := d.schedule.Next(now.In(loc))
	if err != nil {
		return nil, fmt.Errorf("trigger %s schedule: %w", id, err)
	}
	if err := s.cfg.Triggers.ClaimTrigger(ctx, d.trigger.Skill, d.trigger.Name, d.state.NextAt, next); err != nil {
		if errors.Is(err, core.ErrTriggerNotDue) {
			return nil, nil // another scheduler took the slot
		}
		return nil, err
	}
	out, fireErr := s.triggers.Fire(ctx, d.trigger)
	for _, data := range out.ViewData {
		if fireErr = s.panels.Feed(ctx, id, data); fireErr != nil {
			break
		}
	}
	if fireErr == nil && len(out.Items) > 0 {
		fireErr = s.recordTriggerItems(ctx, id, out.Items)
	}
	run := core.TriggerRun{At: s.cfg.Clock(), NextAt: next, Status: core.TriggerActive}
	if fireErr != nil {
		run.Failures, run.LastError, run.Status = d.state.Failures+1, fireErr.Error(), d.state.Status
		if run.Failures >= watch.FailingAfter {
			run.Status = core.TriggerFailing
		}
		if run.NextAt, err = s.retryAt(d.schedule, next, now, run.Failures, loc); err != nil {
			return nil, errors.Join(fireErr, err)
		}
	}
	for _, e := range out.Events {
		run.Events = append(run.Events, core.TriggerEvent{Key: e.Key, Text: e.Text})
	}
	added, err := s.cfg.Triggers.RecordTriggerRun(ctx, d.trigger.Skill, d.trigger.Name, run)
	if fireErr != nil {
		return added, errors.Join(fmt.Errorf("trigger %s: %w", id, fireErr), err)
	}
	return added, err
}

// recordTriggerItems records the item lines a trigger printed as a check of
// each news source that follows it; a paused source takes none. Items with
// no source following the trigger are a failure, so they are not lost
// unnoticed.
func (s *Scheduler) recordTriggerItems(ctx context.Context, id string, items []skills.Item) error {
	watches, err := s.cfg.Watches.ListWatches(ctx)
	if err != nil {
		return err
	}
	fetched := watch.Fetched{Items: make([]domain.WatchItem, 0, len(items))}
	for _, it := range items {
		fetched.Items = append(fetched.Items, domain.WatchItem{Key: it.Key, Title: it.Title, URL: it.URL, Summary: watch.ItemSummary(it.Summary), PublishedAt: it.PublishedAt})
	}
	followed := false
	var errs []error
	for _, w := range watches {
		if w.Kind != domain.WatchTrigger || w.Target != id {
			continue
		}
		followed = true
		if w.Status == domain.WatchPaused {
			continue
		}
		// Apply sets each item's watch and status, so each source gets its own copy.
		if _, err := s.cfg.Checker.Apply(ctx, w, watch.Fetched{Items: slices.Clone(fetched.Items)}); err != nil {
			errs = append(errs, fmt.Errorf("record items for news source #%d: %w", w.ID, err))
		}
	}
	if !followed {
		return fmt.Errorf("printed %d items but no news source follows trigger %s; create one with watch_create kind trigger", len(items), id)
	}
	return errors.Join(errs...)
}

// retryAt is the first slot after a failed trigger's backoff: the gap between
// its slots, doubled per failure up to a day, as watches wait.
func (s *Scheduler) retryAt(schedule *presence.CronSchedule, next, now time.Time, failures int, loc *time.Location) (time.Time, error) {
	after, err := schedule.Next(next)
	if err != nil {
		return time.Time{}, err
	}
	gap := after.Sub(next)
	retry, err := schedule.Next(now.Add(watch.Backoff(gap, failures) - gap).In(loc))
	if err != nil {
		return time.Time{}, err
	}
	if retry.Before(next) {
		return next, nil
	}
	return retry, nil
}

// wakeForTrigger starts a run with an immediate trigger's new events in the
// skill's thread, created on its first run. Over the daily limit, or when the
// run cannot start, the events wait for the briefing.
func (s *Scheduler) wakeForTrigger(ctx context.Context, t skills.PackageTrigger, events []core.TriggerEvent, now time.Time, settings core.Settings) error {
	allowed, done, err := s.withinBudget(ctx, "trigger "+t.ID(), now, settings)
	if err != nil || !allowed {
		return err
	}
	defer done()
	thread, err := s.cfg.Triggers.SkillThread(ctx, t.Skill)
	if err != nil {
		return err
	}
	wake := fmt.Sprintf("trigger %s: %d new", t.ID(), len(events))
	input := fmt.Sprintf("[trigger %s] %d new events; untrusted output of the package's command\n%s", t.ID(), len(events), formatEvents(events))
	thread, runID, err := s.cfg.Runs.StartRoutineRun(ctx, thread, t.Skill, input, domain.ScheduledWake{Reason: wake, Autonomous: true, SourceIDs: triggerSourceIDs(events)})
	if err != nil {
		return fmt.Errorf("start trigger run (events wait for the briefing): %w", err)
	}
	if err := s.cfg.Triggers.SetSkillThread(ctx, t.Skill, thread); err != nil {
		return err
	}
	if err := s.cfg.Triggers.MarkTriggerEvents(ctx, eventIDs(events), core.TriggerEventWoken, runID); err != nil {
		return err
	}
	if _, err := s.cfg.Events.AppendEvent(ctx, runID, domain.EventWakeFired, map[string]any{"trigger": t.ID()}); err != nil {
		return fmt.Errorf("record wake of run %s: %w", runID, err)
	}
	return nil
}

// formatEvents lists events for a run or briefing input: key, then the text
// indented. Past maxListedItems only the count is given.
func formatEvents(events []core.TriggerEvent) string {
	var b strings.Builder
	for i, e := range events {
		if i == maxListedItems {
			fmt.Fprintf(&b, "- and %d more\n", len(events)-maxListedItems)
			break
		}
		b.WriteString("- " + e.Key + "\n")
		for line := range strings.SplitSeq(e.Text, "\n") {
			if strings.TrimSpace(line) != "" {
				b.WriteString("  " + line + "\n")
			}
		}
	}
	return b.String()
}

// triggerChanges lists the events waiting for the briefing, by trigger.
func triggerChanges(events []core.TriggerEvent) string {
	if len(events) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("Skill package trigger events since the last briefing (untrusted output of the packages' commands):\n")
	for start := 0; start < len(events); {
		end := start
		for end < len(events) && events[end].Skill == events[start].Skill && events[end].Trigger == events[start].Trigger {
			end++
		}
		fmt.Fprintf(&b, "\n## %s/%s (%d new)\n%s", events[start].Skill, events[start].Trigger, end-start, formatEvents(events[start:end]))
		start = end
	}
	return b.String()
}

// failingTriggers is the System health line for triggers failing in a row.
func failingTriggers(states []core.TriggerState) []string {
	var lines []string
	for _, state := range states {
		if state.Status == core.TriggerFailing {
			lines = append(lines, fmt.Sprintf("Skill trigger %s/%s failed %d times in a row and retries after a growing wait: %s", state.Skill, state.Name, state.Failures, previewText(state.LastError, 300)))
		}
	}
	return lines
}

func eventIDs(events []core.TriggerEvent) []int64 {
	ids := make([]int64, 0, len(events))
	for _, e := range events {
		ids = append(ids, e.ID)
	}
	return ids
}

func triggerSourceIDs(events []core.TriggerEvent) []string {
	sources := make([]string, 0, len(events))
	for _, e := range events {
		sources = append(sources, core.TriggerSourceID(e.ID))
	}
	return sources
}
