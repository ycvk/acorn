package api

import (
	"time"

	"github.com/ycvk/acorn/core"
	"github.com/ycvk/acorn/skills"
)

// SkillSummaryDTO is one stored skill in the owner's list.
type SkillSummaryDTO struct {
	Name            string    `json:"name"`
	Description     string    `json:"description,omitempty"`
	Revision        int64     `json:"revision"`
	Author          string    `json:"author"`
	UpdatedAt       time.Time `json:"updated_at"`
	Retired         bool      `json:"retired"`
	Eligible        bool      `json:"eligible"`
	DisabledReasons []string  `json:"disabled_reasons,omitempty"`
	FileCount       int       `json:"file_count"`
	HasManifest     bool      `json:"has_manifest"`
	Problem         string    `json:"problem,omitempty"`
}

type SkillSecretDTO struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
}

// SkillRevisionSummaryDTO is one revision in a skill's history. SHA256
// names the package it holds.
type SkillRevisionSummaryDTO struct {
	Revision int64     `json:"revision"`
	Author   string    `json:"author"`
	RunID    string    `json:"run_id,omitempty"`
	At       time.Time `json:"at"`
	Retired  bool      `json:"retired"`
	SHA256   string    `json:"sha256"`
}

type SkillDiffLineDTO struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

type SkillDiffHunkDTO struct {
	OldStart int                `json:"old_start"`
	NewStart int                `json:"new_start"`
	Lines    []SkillDiffLineDTO `json:"lines"`
}

type SkillFileDiffDTO struct {
	Path   string             `json:"path"`
	Change string             `json:"change"`
	Binary bool               `json:"binary"`
	Hunks  []SkillDiffHunkDTO `json:"hunks"`
}

type SkillDiffDTO struct {
	Name  string             `json:"name"`
	From  int64              `json:"from"`
	To    int64              `json:"to"`
	Files []SkillFileDiffDTO `json:"files"`
}

func skillSummaryDTO(o SkillOverview) SkillSummaryDTO {
	skill := o.Entry.Skill
	return SkillSummaryDTO{
		Name:            skill.ID,
		Description:     o.Entry.Spec.Description,
		Revision:        skill.Revision,
		Author:          string(skill.Author),
		UpdatedAt:       skill.UpdatedAt,
		Retired:         skill.Retired,
		Eligible:        o.Eligible,
		DisabledReasons: append([]string(nil), o.Reasons...),
		FileCount:       len(skill.Files),
		HasManifest:     skills.HasManifest(skill.Files),
		Problem:         o.Entry.Problem,
	}
}

func skillSecretDTOs(states []SkillSecretState) []SkillSecretDTO {
	out := make([]SkillSecretDTO, 0, len(states))
	for _, s := range states {
		out = append(out, SkillSecretDTO(s))
	}
	return out
}

func skillRevisionSummaryDTO(r core.SkillRevision) SkillRevisionSummaryDTO {
	return SkillRevisionSummaryDTO{Revision: r.Revision, Author: string(r.Author), RunID: r.RunID, At: r.At, Retired: r.Retired, SHA256: skills.RevisionHash(r)}
}

func skillDiffDTO(name string, from, to int64, files []skills.FileDiff) SkillDiffDTO {
	out := SkillDiffDTO{Name: name, From: from, To: to, Files: make([]SkillFileDiffDTO, 0, len(files))}
	for _, f := range files {
		file := SkillFileDiffDTO{Path: f.Path, Change: string(f.Change), Binary: f.Binary, Hunks: make([]SkillDiffHunkDTO, 0, len(f.Hunks))}
		for _, h := range f.Hunks {
			hunk := SkillDiffHunkDTO{OldStart: h.OldStart, NewStart: h.NewStart, Lines: make([]SkillDiffLineDTO, 0, len(h.Lines))}
			for _, l := range h.Lines {
				hunk.Lines = append(hunk.Lines, SkillDiffLineDTO{Kind: string(l.Kind), Text: l.Text})
			}
			file.Hunks = append(file.Hunks, hunk)
		}
		out.Files = append(out.Files, file)
	}
	return out
}
