package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/skills"
	"github.com/ycvk/acorn/internal/wire"
)

// runSmoke runs a single owner-local smoke task through the real runtime and
// prints its terminal outcome. It is a non-interactive, one-shot operator probe
// (sibling of `acorn doctor`), not a terminal chat surface: it answers "does my
// install actually execute a run, and if not, what is the real error" without
// needing a paired mobile device.
func runSmoke(ctx context.Context, args []string) error { return runOnce(ctx, "smoke", args) }

// runRun executes one owner task and prints its terminal outcome
// synchronously, as smoke does; with --repo it opens a coding thread first
// and runs the task there.
func runRun(ctx context.Context, args []string) error { return runOnce(ctx, "run", args) }

// runOnce is acorn run and acorn smoke, named name: one task through
// RunOnce, its outcome printed as text or JSON.
func runOnce(ctx context.Context, name string, args []string) error {
	fs := newFlagSet(name)
	configPath := addConfigFlag(fs)
	input := fs.String("input", "", "task input to send (or pass as positional args)")
	jsonMode := fs.Bool("json", false, "print the run result as JSON")
	var repo *string
	var here *bool
	if name == "run" {
		repo = fs.String("repo", "", "open a coding thread in the git repository this directory is in and run there")
		here = fs.Bool("here", false, "with --repo, work in the repository's checkout instead of a new worktree")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if repo != nil && *here && *repo == "" {
		return errors.New("--here needs --repo")
	}
	text := strings.TrimSpace(*input)
	if text == "" {
		text = strings.TrimSpace(strings.Join(fs.Args(), " "))
	}
	if text == "" {
		return fmt.Errorf(`%[1]s input is required: acorn %[1]s "your task" or acorn %[1]s --input "..."`, name)
	}
	return withContainer(ctx, *configPath, func(container *wire.Container) error {
		threadID := ""
		if repo != nil && *repo != "" {
			dir, err := filepath.Abs(*repo)
			if err != nil {
				return err
			}
			opened, err := container.Services().Coding.OpenThread(ctx, oakapi.OpenThreadRequest{Repo: dir, Here: *here})
			if err != nil {
				return fmt.Errorf("open a coding thread: %w", err)
			}
			threadID = opened.Thread.ID
			if !*jsonMode {
				fmt.Printf("Thread %s in %s (branch %s, %s)\n", threadID, opened.Thread.WorkDir, opened.Branch, opened.Mode)
			}
		}
		result, err := container.RunOnce(ctx, threadID, text)
		if err != nil {
			// In --json mode the run could not start (e.g. execution_not_ready); a
			// scripted consumer still expects parseable JSON on stdout, not just a
			// stderr string. Emit a failed-status object, then return the error so
			// the exit code stays non-zero.
			if *jsonMode {
				body, mErr := json.MarshalIndent(smokeCommandOutput{Status: "failed", Error: err.Error()}, "", "  ")
				if mErr != nil {
					return errors.Join(err, fmt.Errorf("encode %s result: %w", name, mErr))
				}
				fmt.Println(string(body))
			}
			return err
		}
		out, err := renderSmokeResult(result, *jsonMode)
		if err != nil {
			return err
		}
		fmt.Print(out)
		return smokeRunError(name, result)
	})
}

// smokeRunError reports whether a smoke run completed cleanly. Only "succeeded"
// is a clean success (exit 0). "failed" carries the failure reason; "interrupted"
// (and any other non-succeeded terminal status) means the run did NOT complete —
// it must not masquerade as success via a zero exit code, since operators and
// scripts rely on the exit code to gate "did my install actually run a task".
func smokeRunError(name string, result *wire.RunOnceResult) error {
	switch result.Status {
	case "succeeded":
		return nil
	case "failed":
		return fmt.Errorf("%s run %s failed: %s", name, result.RunID, skills.FirstNonEmpty(result.Error, "no error detail recorded"))
	default:
		return fmt.Errorf("%s run %s did not complete (status=%s)", name, result.RunID, result.Status)
	}
}

type smokeCommandOutput struct {
	RunID  string `json:"run_id"`
	Status string `json:"status"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

// renderSmokeResult renders a smoke run outcome as human text or JSON. It is a
// pure function so the formatting is unit-testable without a live runtime.
func renderSmokeResult(result *wire.RunOnceResult, jsonMode bool) (string, error) {
	if result == nil {
		return "", errors.New("smoke result is nil")
	}
	if jsonMode {
		body, err := json.MarshalIndent(smokeCommandOutput{
			RunID:  result.RunID,
			Status: result.Status,
			Output: result.Output,
			Error:  result.Error,
		}, "", "  ")
		if err != nil {
			return "", fmt.Errorf("encode smoke result: %w", err)
		}
		return string(body) + "\n", nil
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Run: %s\n", result.RunID)
	fmt.Fprintf(&b, "Status: %s\n", result.Status)
	if strings.TrimSpace(result.Output) != "" {
		fmt.Fprintf(&b, "Output:\n%s\n", result.Output)
	}
	if strings.TrimSpace(result.Error) != "" {
		fmt.Fprintf(&b, "Error: %s\n", result.Error)
	}
	return b.String(), nil
}
