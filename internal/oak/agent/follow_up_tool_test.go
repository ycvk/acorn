package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	einotool "github.com/cloudwego/eino/components/tool"

	"github.com/ycvk/acorn/internal/core"
	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/oak/settings"
	"github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/tools"
	"github.com/ycvk/acorn/internal/workstation"
)

var followUpNow = time.Date(2026, 11, 3, 8, 0, 0, 0, time.UTC)

const workstationTestToken = "0123456789abcdef0123456789abcdef"

// followUpSpecs builds shell and follow_up on a real workstation server and
// store, for calls in run run_send of thread thread_send.
func followUpSpecs(t *testing.T) (map[string]core.ToolSpec, *store.Store) {
	t.Helper()
	server, err := workstation.NewServer(workstation.ServerConfig{Home: t.TempDir(), Token: workstationTestToken, Supervisor: workstation.NewSupervisor(io.Discard)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Close)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	client, err := workstation.NewClient(ts.URL, workstationTestToken, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.CreateSession(context.Background(), "thread_send", "files"); err != nil {
		t.Fatal(err)
	}
	bridge := fixedArtifactContext{runID: "run_send", sessionID: "thread_send"}
	specs, err := tools.BuildWorkstationToolSpecs(tools.WorkstationToolsConfig{Service: client, Files: db, Context: bridge, MaxOutputBytes: 4096, MaxSendBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	followUp, err := runTools(FollowUpToolDeps{Jobs: client, FollowUps: db, Context: bridge, Settings: settings.Fixed(domain.Settings{Location: time.UTC}), Clock: func() time.Time { return followUpNow }})()
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]core.ToolSpec{}
	for _, spec := range append(specs, followUp...) {
		byName[spec.Name] = spec
	}
	return byName, db
}

func invoke(t *testing.T, spec core.ToolSpec, args string) (string, error) {
	t.Helper()
	return spec.Tool.(einotool.InvokableTool).InvokableRun(context.Background(), args)
}

// follow_up waits on a running job or on a path, up to its deadline, and
// cancels only what still waits.
func TestFollowUpWaitsOnJobsAndFiles(t *testing.T) {
	specs, db := followUpSpecs(t)
	out, err := invoke(t, specs["shell"], `{"command":"sleep 30","wait_seconds":0}`)
	var running tools.ShellOutput
	if err != nil || json.Unmarshal([]byte(out), &running) != nil {
		t.Fatalf("shell = %s err = %v", out, err)
	}
	out, err = invoke(t, specs["shell"], `{"command":"true"}`)
	var ended tools.ShellOutput
	if err != nil || json.Unmarshal([]byte(out), &ended) != nil {
		t.Fatalf("shell = %s err = %v", out, err)
	}

	out, err = invoke(t, specs["follow_up"], `{"task":"下载完就整理","job_id":"`+running.JobID+`","output_contains":"100%"}`)
	var waiting FollowUpOutput
	if err != nil || json.Unmarshal([]byte(out), &waiting) != nil || waiting.State != domain.FollowUpWaiting || waiting.Deadline != "2026-11-04 Wed 08:00" {
		t.Fatalf("follow_up = %s err = %v", out, err)
	}
	out, err = invoke(t, specs["follow_up"], `{"task":"书到了就读","path":"books/book.epub","within":"3d"}`)
	var file FollowUpOutput
	if err != nil || json.Unmarshal([]byte(out), &file) != nil || file.Deadline != "2026-11-06 Fri 08:00" {
		t.Fatalf("follow_up = %s err = %v", out, err)
	}
	for args, want := range map[string]string{
		`{"task":"x","job_id":"` + ended.JobID + `"}`:                     "already ended",
		`{"task":"x","job_id":"job-00000000"}`:                            "job not found",
		`{"task":"x","job_id":"` + running.JobID + `","path":"a"}`:        "either job_id or path",
		`{"task":"x","path":"a","output_contains":"done"}`:                "needs job_id",
		`{"task":"x","path":"a","within":"8d"}`:                           "at most",
		`{"job_id":"` + running.JobID + `"}`:                              "task is required",
		`{"cancel":` + strconv.FormatInt(waiting.ID, 10) + `,"task":"x"}`: "cancel alone",
	} {
		if _, err := invoke(t, specs["follow_up"], args); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("follow_up %s err = %v, want %q", args, err, want)
		}
	}
	all, err := db.WaitingFollowUps(context.Background(), "thread_send")
	if err != nil || len(all) != 2 || all[0].JobID != running.JobID || all[0].OutputContains != "100%" || all[0].SourceRunID != "run_send" || all[1].Path != "books/book.epub" {
		t.Fatalf("waiting = %+v, %v", all, err)
	}
	out, err = invoke(t, specs["follow_up"], `{"cancel":`+strconv.FormatInt(waiting.ID, 10)+`}`)
	if err != nil || !strings.Contains(out, `"state":"cancelled"`) {
		t.Fatalf("cancel = %s err = %v", out, err)
	}
	if _, err := invoke(t, specs["follow_up"], `{"cancel":`+strconv.FormatInt(waiting.ID, 10)+`}`); err == nil || !strings.Contains(err.Error(), "not waiting") {
		t.Fatalf("second cancel err = %v", err)
	}
}

// Without a workstation follow_up is there, disabled with the reason.
func TestFollowUpIsDisabledWithoutAWorkstation(t *testing.T) {
	specs, err := runTools(FollowUpToolDeps{DisabledReason: "workstation.url is not configured"})()
	if err != nil || len(specs) != 1 || specs[0].Name != "follow_up" || specs[0].Enabled() || specs[0].Health.Reason != "workstation.url is not configured" {
		t.Fatalf("follow_up = %+v, %v", specs, err)
	}
	if _, err := runTools(FollowUpToolDeps{})(); err == nil {
		t.Fatal("follow_up without a workstation or a reason built")
	}
}
