package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ycvk/acorn/config"
	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
	"github.com/ycvk/acorn/tools"
)

// SkillLibrary is the skill collection as the owner reads and changes it:
// the skills in use, every stored skill with its history, and the owner's
// own changes, which no approval gates.
type SkillLibrary interface {
	Scan(ctx context.Context) (*skills.ScanResult, error)
	Entry(ctx context.Context, name string) (skills.Entry, error)
	Revisions(ctx context.Context, name string) ([]core.SkillRevision, error)
	Version(ctx context.Context, name string, revision int64) (skills.Version, error)
	MissingSecrets(ctx context.Context, spec skills.Spec) ([]string, error)
	Import(ctx context.Context, entries []core.SkillFile, replace bool) (core.Skill, error)
	Rollback(ctx context.Context, name string, revision, baseRevision int64) (core.Skill, error)
	SetSecret(ctx context.Context, name, secret, value string) error
}

type SkillService struct {
	cfg     *config.Config
	library SkillLibrary
	// extraTools are the tools runs have besides the runtime's own, by name.
	extraTools []string
}

// NewSkillService judges skills eligible by the runtime's tools, those of
// the configured MCP providers and extraTools.
func NewSkillService(cfg *config.Config, library SkillLibrary, extraTools []string) (*SkillService, error) {
	if library == nil {
		return nil, errors.New("skill service: library is required")
	}
	return &SkillService{cfg: cfg, library: library, extraTools: extraTools}, nil
}

// Import installs a package the owner read from a directory or zip. An
// existing skill of the same name is replaced only when replace is set.
func (s *SkillService) Import(ctx context.Context, entries []core.SkillFile, replace bool) (core.Skill, error) {
	return s.library.Import(ctx, entries, replace)
}

func (s *SkillService) Snapshot(ctx context.Context) (*skills.Snapshot, error) {
	scan, err := s.library.Scan(ctx)
	if err != nil {
		return nil, err
	}
	snapshot := skills.BuildSnapshot(*scan, s.eligibility())
	return &snapshot, nil
}

func (s *SkillService) Health(ctx context.Context) (*skills.HealthReport, error) {
	scan, err := s.library.Scan(ctx)
	if err != nil {
		return nil, err
	}
	report := skills.BuildHealthReport(*scan, s.eligibility())
	return &report, nil
}

// List is the skills in use as a run sees them, at most limit of them when
// limit is positive.
func (s *SkillService) List(ctx context.Context, limit int) ([]skills.View, error) {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	items := snapshot.Skills
	if limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	return items, nil
}

// Get is one skill in use as a run sees it.
func (s *SkillService) Get(ctx context.Context, name string) (*skills.View, error) {
	snapshot, err := s.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	for _, item := range snapshot.Skills {
		if item.Name == name {
			return new(skills.CopyView(item)), nil
		}
	}
	return nil, fmt.Errorf("%w: %s", core.ErrSkillNotFound, name)
}

// SkillOverview is a stored skill with whether the next run lists it, and
// why not. A retired skill or one that does not parse is never listed.
type SkillOverview struct {
	Entry    skills.Entry
	Eligible bool
	Reasons  []string
}

// overview says whether the next run lists a skill: it is in use, parses,
// has the tools it requires and the values of its package's secrets.
func (s *SkillService) overview(ctx context.Context, entry skills.Entry, eligibility skills.EligibilityContext) (SkillOverview, error) {
	out := SkillOverview{Entry: entry}
	if entry.Skill.Retired || entry.Problem != "" {
		return out, nil
	}
	view := skills.Evaluate(entry.Spec, eligibility)
	missing, err := s.library.MissingSecrets(ctx, entry.Spec)
	if err != nil {
		return SkillOverview{}, err
	}
	if len(missing) > 0 {
		view = skills.Disable(view, "missing_secrets:"+strings.Join(missing, ","))
	}
	out.Eligible, out.Reasons = view.Eligible, view.DisabledReasons
	return out, nil
}

func (s *SkillService) overviewOf(ctx context.Context, name string) (SkillOverview, error) {
	entry, err := s.library.Entry(ctx, name)
	if err != nil {
		return SkillOverview{}, err
	}
	return s.overview(ctx, entry, s.eligibility())
}

func (s *SkillService) summaryOf(ctx context.Context, name string) (SkillSummaryDTO, error) {
	overview, err := s.overviewOf(ctx, name)
	if err != nil {
		return SkillSummaryDTO{}, err
	}
	return skillSummaryDTO(overview), nil
}

// SkillSecretState says whether a secret a package declares has a value.
type SkillSecretState struct {
	Name string
	Set  bool
}

func (s *SkillService) secretStates(ctx context.Context, spec skills.Spec) ([]SkillSecretState, error) {
	missing, err := s.library.MissingSecrets(ctx, spec)
	if err != nil {
		return nil, err
	}
	out := make([]SkillSecretState, 0, len(spec.Secrets))
	for _, name := range spec.Secrets {
		out = append(out, SkillSecretState{Name: name, Set: !slices.Contains(missing, name)})
	}
	return out, nil
}

// Revisions lists a skill's revisions, newest first.
func (s *SkillService) Revisions(ctx context.Context, name string) ([]SkillRevisionSummaryDTO, error) {
	revisions, err := s.library.Revisions(ctx, name)
	if err != nil {
		return nil, err
	}
	out := make([]SkillRevisionSummaryDTO, 0, len(revisions))
	for _, r := range revisions {
		out = append(out, skillRevisionSummaryDTO(r))
	}
	return out, nil
}

// Diff compares two revisions of a skill file by file.
func (s *SkillService) Diff(ctx context.Context, name string, from, to int64) (SkillDiffDTO, error) {
	older, err := s.library.Version(ctx, name, from)
	if err != nil {
		return SkillDiffDTO{}, err
	}
	newer, err := s.library.Version(ctx, name, to)
	if err != nil {
		return SkillDiffDTO{}, err
	}
	return skillDiffDTO(name, from, to, skills.Diff(older, newer)), nil
}

// Rollback writes the content of an earlier revision as the owner's
// revision on top of baseRevision; the skill is in use after it.
func (s *SkillService) Rollback(ctx context.Context, name string, revision, baseRevision int64) (SkillSummaryDTO, error) {
	if revision < 1 || baseRevision < 1 {
		return SkillSummaryDTO{}, fmt.Errorf("%w: revision and base_revision must be positive integers", core.ErrSkillInvalid)
	}
	skill, err := s.library.Rollback(ctx, name, revision, baseRevision)
	if err != nil {
		return SkillSummaryDTO{}, err
	}
	return s.summaryOf(ctx, skill.ID)
}

// SetSecret stores the value of a secret a skill's package declares; its
// MCP server and trigger commands get it from the next run on. It returns
// which declared secrets have a value, never a value.
func (s *SkillService) SetSecret(ctx context.Context, name, secret, value string) ([]SkillSecretDTO, error) {
	if err := s.library.SetSecret(ctx, name, secret, value); err != nil {
		return nil, err
	}
	return s.secretsOf(ctx, name)
}

func (s *SkillService) secretsOf(ctx context.Context, name string) ([]SkillSecretDTO, error) {
	entry, err := s.library.Entry(ctx, name)
	if err != nil {
		return nil, err
	}
	states, err := s.secretStates(ctx, entry.Spec)
	if err != nil {
		return nil, err
	}
	return skillSecretDTOs(states), nil
}

func localEligibilityToolNames() []string {
	specs := tools.ConfiguredLocalSpecs()
	names := make([]string, 0, len(specs))
	for _, spec := range specs {
		if spec.Enabled() {
			names = append(names, spec.Name)
		}
	}
	return names
}

func (s *SkillService) eligibility() skills.EligibilityContext {
	availableTools := append(localEligibilityToolNames(), s.extraTools...)
	if s.cfg != nil {
		for _, provider := range s.cfg.MCP.Providers {
			if provider.Enabled {
				availableTools = append(availableTools, provider.ToolNames...)
			}
		}
	}
	return skills.EligibilityContext{AvailableTools: availableTools}
}
