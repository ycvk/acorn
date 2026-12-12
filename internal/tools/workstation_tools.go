package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/local"
	"github.com/ycvk/acorn/internal/textedit"
)

// WorkstationService is what the shell, job, files and send_file tools need
// of the host that runs them.
type WorkstationService interface {
	Resolve(base, path string) string
	StartJob(ctx context.Context, req local.JobStartRequest) (local.JobResult, error)
	Jobs(ctx context.Context, thread string) ([]local.Job, error)
	Job(ctx context.Context, id string) (local.Job, error)
	JobOutput(ctx context.Context, id string, offset int64, limit int) (local.JobOutput, error)
	StopJob(ctx context.Context, id string) (local.Job, error)
	ReadFile(ctx context.Context, req local.ReadRequest) (local.ReadResult, error)
	WriteFile(ctx context.Context, req local.WriteRequest) (local.WriteResult, error)
	EditFile(ctx context.Context, req local.EditRequest) (local.EditResult, error)
	OpenFile(ctx context.Context, path string) (io.ReadCloser, int64, error)
}

// WorkstationToolsConfig carries the host behind shell, job, files and
// send_file and the thread files send_file stores into. WorkDir is the
// directory commands start in and relative paths resolve in: the run's
// thread's own, or the agent's when the thread has none. Thread is the run's
// thread, whose jobs job lists.
type WorkstationToolsConfig struct {
	Service        WorkstationService
	WorkDir        string
	Thread         string
	Files          core.ThreadFiles
	Context        core.ToolCallContextBridge
	MaxOutputBytes int
	MaxSendBytes   int64
}

// defaultShellWaitSeconds is how long shell waits for a command that does
// not say.
const defaultShellWaitSeconds = 120

type ShellInput struct {
	Command     string `json:"command" jsonschema:"required" jsonschema_description:"Bash command line to run, as the owner's own user."`
	Dir         string `json:"dir,omitempty" jsonschema_description:"Working directory: absolute, starting with ~ for the owner's home directory, or relative to the directory commands start in. Defaults to that directory."`
	WaitSeconds *int   `json:"wait_seconds,omitempty" jsonschema_description:"Seconds to wait for the command to end, 0 to 600; defaults to 120. Give 0 to start long work, such as a download or a build, and come back to it."`
}

// ShellOutput is a command's job as the wait left it. Output holds the
// beginning and end of what it printed once it ended, its end while it runs.
type ShellOutput struct {
	JobID           string `json:"job_id"`
	State           string `json:"state"`
	ExitCode        *int   `json:"exit_code,omitempty"`
	Note            string `json:"note,omitempty"`
	Seconds         int64  `json:"seconds"`
	Output          string `json:"output"`
	OutputTruncated bool   `json:"output_truncated,omitempty"`
	OutputPath      string `json:"output_path"`
}

type JobInput struct {
	Action string `json:"action" jsonschema:"required,enum=list,enum=status,enum=output,enum=stop" jsonschema_description:"list shows the newest jobs; status one job; output reads a job's output from offset; stop ends a running job and everything it started."`
	JobID  string `json:"job_id,omitempty" jsonschema_description:"The job, as shell returned it; required except for list."`
	Offset int64  `json:"offset,omitempty" jsonschema_description:"Byte offset to read the output from; output only."`
}

// JobView is a job as the agent sees it.
type JobView struct {
	ID          string     `json:"id"`
	Command     string     `json:"command"`
	State       string     `json:"state"`
	ExitCode    *int       `json:"exit_code,omitempty"`
	Note        string     `json:"note,omitempty"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	OutputBytes int64      `json:"output_bytes"`
	OutputPath  string     `json:"output_path"`
	OutputGone  bool       `json:"output_gone,omitempty"`
}

type JobToolOutput struct {
	Jobs       []JobView `json:"jobs,omitempty"`
	Job        *JobView  `json:"job,omitempty"`
	Text       string    `json:"text,omitempty"`
	Offset     int64     `json:"offset,omitempty"`
	NextOffset int64     `json:"next_offset,omitempty"`
}

type FilesInput struct {
	Action  string     `json:"action" jsonschema:"required,enum=read,enum=write,enum=edit" jsonschema_description:"read returns a text file; write creates or replaces one, creating parent directories; edit changes parts of an existing one and leaves the rest as it is."`
	Path    string     `json:"path" jsonschema:"required" jsonschema_description:"File path: absolute, starting with ~ for the owner's home directory, or relative to the directory commands start in."`
	Content string     `json:"content,omitempty" jsonschema_description:"Full file content for write."`
	Edits   []TextEdit `json:"edits,omitempty" jsonschema_description:"For edit: the changes, all made against the file as it is now. Each old text must occur exactly once in the file, and edits must not overlap; either all apply or none does."`
}

// TextEdit replaces one piece of a text.
type TextEdit struct {
	Old string `json:"old" jsonschema:"required" jsonschema_description:"Text to replace, copied from the file with enough around it to occur only once. Whitespace at line ends and typographic quotes and dashes may differ."`
	New string `json:"new" jsonschema:"required" jsonschema_description:"Replacement text; empty removes the old text."`
}

// FilesApproval shows the text a files call would write: a write whole, an
// edit change by change. A call that writes nothing has none.
func FilesApproval(arguments string) (string, error) {
	var args FilesInput
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return "", fmt.Errorf("files arguments: %w", err)
	}
	switch args.Action {
	case "write":
		return fmt.Sprintf("写入 %s，全文如下：\n\n%s", args.Path, args.Content), nil
	case "edit":
		var b strings.Builder
		fmt.Fprintf(&b, "修改 %s 的 %d 处：", args.Path, len(args.Edits))
		for i, e := range args.Edits {
			fmt.Fprintf(&b, "\n\n第 %d 处，原文：\n%s\n改为：\n%s", i+1, e.Old, e.New)
		}
		return b.String(), nil
	default:
		return "", nil
	}
}

// TextEdits are the edits as textedit applies them.
func TextEdits(edits []TextEdit) []textedit.Edit {
	out := make([]textedit.Edit, 0, len(edits))
	for _, e := range edits {
		out = append(out, textedit.Edit{Old: e.Old, New: e.New})
	}
	return out
}

type SendFileInput struct {
	Path string `json:"path" jsonschema:"required" jsonschema_description:"File to send: absolute, starting with ~ for the owner's home directory, or relative to the directory commands start in."`
	Name string `json:"name,omitempty" jsonschema_description:"Name the owner sees, such as 红楼梦.epub. Defaults to the file's own name."`
}

type SendFileOutput struct {
	FileID    string `json:"file_id"`
	Name      string `json:"name"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
}

type FilesOutput struct {
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Bytes     int    `json:"bytes,omitempty"`
	// Lines is where each edit's new text starts, counted from 1.
	Lines []int `json:"lines,omitempty"`
}

// BuildWorkstationToolSpecs returns the specs for shell, job, files and
// send_file.
func BuildWorkstationToolSpecs(cfg WorkstationToolsConfig) ([]core.ToolSpec, error) {
	if cfg.Service == nil {
		return nil, errors.New("workstation tools need the host that runs them")
	}
	if cfg.MaxOutputBytes < 1 || cfg.MaxSendBytes < 1 {
		return nil, errors.New("workstation tools need a positive MaxOutputBytes and MaxSendBytes")
	}
	if cfg.WorkDir == "" {
		return nil, errors.New("workstation tools need the directory commands start in")
	}
	if cfg.Files == nil || cfg.Context == nil {
		return nil, errors.New("workstation tools need thread files and the tool call context")
	}
	shell, err := buildShellTool(cfg)
	if err != nil {
		return nil, err
	}
	job, err := buildJobTool(cfg)
	if err != nil {
		return nil, err
	}
	files, err := buildFilesTool(cfg)
	if err != nil {
		return nil, err
	}
	send, err := buildSendFileTool(cfg)
	if err != nil {
		return nil, err
	}
	return []core.ToolSpec{enabledLocalSpec("shell", shell), enabledLocalSpec("job", job), enabledLocalSpec("files", files), enabledLocalSpec("send_file", send)}, nil
}

func buildShellTool(cfg WorkstationToolsConfig) (einotool.BaseTool, error) {
	description := fmt.Sprintf("Run a bash command on the owner's Mac, as the owner's own user, with the programs the owner installed, such as git and gh. Commands start in %s unless dir says otherwise; ~ is the owner's home directory. "+
		"Every command runs as a job: shell waits up to wait_seconds for it, and a command still running then keeps running in the background, for up to %d hours, with its job_id. "+
		"Output is stdout and stderr together; the whole of it stays in output_path, and the result shows its beginning and end. Check, read or stop a job with the job tool, and set a follow_up to be woken when it ends.", cfg.WorkDir, local.MaxJobSeconds/3600)
	return LocalTool("shell", description, func(ctx context.Context, input ShellInput) (ShellOutput, error) {
		if strings.TrimSpace(input.Command) == "" {
			return ShellOutput{}, errors.New("shell: command is required")
		}
		wait := defaultShellWaitSeconds
		if input.WaitSeconds != nil {
			wait = *input.WaitSeconds
		}
		if wait < 0 || wait > local.MaxJobWaitSeconds {
			return ShellOutput{}, fmt.Errorf("shell: wait_seconds must be between 0 and %d", local.MaxJobWaitSeconds)
		}
		got, err := cfg.Service.StartJob(ctx, local.JobStartRequest{
			Thread:         cfg.Thread,
			Command:        input.Command,
			Dir:            cfg.Service.Resolve(cfg.WorkDir, input.Dir),
			WaitSeconds:    wait,
			MaxOutputBytes: cfg.MaxOutputBytes,
		})
		if err != nil {
			return ShellOutput{}, err
		}
		job := got.Job
		end := time.Now()
		if job.EndedAt != nil {
			end = *job.EndedAt
		}
		return ShellOutput{
			JobID:           job.ID,
			State:           job.State,
			ExitCode:        job.ExitCode,
			Note:            job.Note,
			Seconds:         int64(end.Sub(job.StartedAt).Seconds()),
			Output:          got.Output,
			OutputTruncated: got.OutputTruncated,
			OutputPath:      job.OutputPath,
		}, nil
	})
}

func buildJobTool(cfg WorkstationToolsConfig) (einotool.BaseTool, error) {
	description := fmt.Sprintf("Check on the jobs shell started in this conversation: list the newest, see one's state, read its output %d bytes at a time from an offset, or stop it. A job is running, exited (with its exit code), stopped, or lost when Acorn quit while it ran.", cfg.MaxOutputBytes)
	return LocalTool("job", description, func(ctx context.Context, input JobInput) (JobToolOutput, error) {
		if input.Action != "list" && strings.TrimSpace(input.JobID) == "" {
			return JobToolOutput{}, fmt.Errorf("job: job_id is required for %s", input.Action)
		}
		switch input.Action {
		case "list":
			jobs, err := cfg.Service.Jobs(ctx, cfg.Thread)
			if err != nil {
				return JobToolOutput{}, err
			}
			out := JobToolOutput{Jobs: []JobView{}}
			for _, job := range jobs {
				out.Jobs = append(out.Jobs, jobView(job))
			}
			return out, nil
		case "status":
			job, err := cfg.Service.Job(ctx, input.JobID)
			if err != nil {
				return JobToolOutput{}, err
			}
			view := jobView(job)
			return JobToolOutput{Job: &view}, nil
		case "output":
			got, err := cfg.Service.JobOutput(ctx, input.JobID, input.Offset, cfg.MaxOutputBytes)
			if err != nil {
				return JobToolOutput{}, err
			}
			view := jobView(got.Job)
			return JobToolOutput{Job: &view, Text: got.Text, Offset: got.Offset, NextOffset: got.NextOffset}, nil
		case "stop":
			job, err := cfg.Service.StopJob(ctx, input.JobID)
			if err != nil {
				return JobToolOutput{}, err
			}
			view := jobView(job)
			return JobToolOutput{Job: &view}, nil
		default:
			return JobToolOutput{}, fmt.Errorf("job: action must be list, status, output or stop, got %q", input.Action)
		}
	})
}

func jobView(job local.Job) JobView {
	return JobView{ID: job.ID, Command: job.Command, State: job.State, ExitCode: job.ExitCode, Note: job.Note, StartedAt: job.StartedAt, EndedAt: job.EndedAt, OutputBytes: job.OutputBytes, OutputPath: job.OutputPath, OutputGone: job.OutputGone}
}

func buildFilesTool(cfg WorkstationToolsConfig) (einotool.BaseTool, error) {
	description := fmt.Sprintf("Read, write or edit a UTF-8 text file on the owner's Mac. Relative paths are in %s; ~ is the owner's home directory. read returns at most %d bytes and says when the file is longer. To change part of a file, such as a line of a script or a setting, use edit instead of writing the whole file again; line endings stay as they were. Use shell for other files and listings.", cfg.WorkDir, cfg.MaxOutputBytes)
	return LocalTool("files", description, func(ctx context.Context, input FilesInput) (FilesOutput, error) {
		if strings.TrimSpace(input.Path) == "" {
			return FilesOutput{}, errors.New("files: path is required")
		}
		path := cfg.Service.Resolve(cfg.WorkDir, input.Path)
		switch input.Action {
		case "read":
			got, err := cfg.Service.ReadFile(ctx, local.ReadRequest{Path: path, MaxBytes: cfg.MaxOutputBytes})
			if err != nil {
				return FilesOutput{}, err
			}
			return FilesOutput{Path: got.Path, Content: got.Content, Size: got.Size, Truncated: got.Truncated}, nil
		case "write":
			got, err := cfg.Service.WriteFile(ctx, local.WriteRequest{Path: path, Content: input.Content})
			if err != nil {
				return FilesOutput{}, err
			}
			return FilesOutput{Path: got.Path, Bytes: got.Bytes}, nil
		case "edit":
			got, err := cfg.Service.EditFile(ctx, local.EditRequest{Path: path, Edits: TextEdits(input.Edits)})
			if err != nil {
				return FilesOutput{}, err
			}
			return FilesOutput{Path: got.Path, Bytes: got.Bytes, Lines: got.Lines}, nil
		default:
			return FilesOutput{}, fmt.Errorf("files: action must be read, write or edit, got %q", input.Action)
		}
	})
}

func buildSendFileTool(cfg WorkstationToolsConfig) (einotool.BaseTool, error) {
	description := fmt.Sprintf("Send the owner a file from the owner's Mac, such as a book or document you downloaded or a file you made. It appears under your reply in this conversation, where the owner can open or save it; images show inline. Files are at most %d MiB. Say in your reply what you sent.", cfg.MaxSendBytes>>20)
	return LocalTool("send_file", description, func(ctx context.Context, input SendFileInput) (SendFileOutput, error) {
		if strings.TrimSpace(input.Path) == "" {
			return SendFileOutput{}, errors.New("send_file: path is required")
		}
		sessionID, runID := strings.TrimSpace(cfg.Context.CurrentSessionID(ctx)), strings.TrimSpace(cfg.Context.CurrentRunID(ctx))
		if sessionID == "" || runID == "" {
			return SendFileOutput{}, errors.New("send_file needs the current conversation and run")
		}
		content, size, err := cfg.Service.OpenFile(ctx, cfg.Service.Resolve(cfg.WorkDir, input.Path))
		if err != nil {
			return SendFileOutput{}, err
		}
		defer content.Close()
		if size > cfg.MaxSendBytes {
			return SendFileOutput{}, fmt.Errorf("send_file: %s is %d bytes, more than the %d MiB a file can be", input.Path, size, cfg.MaxSendBytes>>20)
		}
		name := input.Name
		if strings.TrimSpace(name) == "" {
			name = path.Base(input.Path)
		}
		file, err := cfg.Files.SaveThreadFile(ctx, core.ThreadFileWrite{SessionID: sessionID, RunID: runID, Origin: core.ThreadFileFromAgent, Name: name, Content: content, MaxBytes: cfg.MaxSendBytes})
		if err != nil {
			return SendFileOutput{}, err
		}
		return SendFileOutput{FileID: file.ID, Name: file.Name, MIMEType: file.MIME, SizeBytes: file.Size}, nil
	})
}
