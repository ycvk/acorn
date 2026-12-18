package local

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The login shell's startup files set the environment; what they print and
// the shell's own variables are left out.
func TestLoginShellEnvIsWhatTheStartupFilesLeave(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	profile := "echo welcome\nexport OAK_PROBE='from the profile'\nexport OAK_LINES='one\ntwo'\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := LoginShellEnv(context.Background(), "/bin/bash")
	if err != nil {
		t.Fatal(err)
	}
	if env["OAK_PROBE"] != "from the profile" || env["OAK_LINES"] != "one\ntwo" || env["HOME"] != home {
		t.Fatalf("env = %v", env)
	}
	for _, name := range []string{"PWD", "SHLVL", "_"} {
		if _, ok := env[name]; ok {
			t.Fatalf("env has the shell's own %s", name)
		}
	}
}

// The shell leads a session of its own, so it has no controlling terminal: a
// terminal stops an interactive shell outside its foreground process group,
// and the shell of an app started from a terminal would never finish.
func TestLoginShellEnvRunsTheShellInItsOwnSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	profile := "export OAK_SHELL_STATE=\"$(ps -o stat= -p $$)\"\n"
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}
	env, err := LoginShellEnv(context.Background(), "/bin/bash")
	if err != nil {
		t.Fatal(err)
	}
	// ps marks a session leader with an s in the process state.
	if state := env["OAK_SHELL_STATE"]; !strings.Contains(state, "s") {
		t.Fatalf("the shell does not lead a session: state %q", state)
	}
}

// A shell whose startup files do not finish is stopped when ctx ends, and
// the failure names the shell.
func TestLoginShellEnvStopsAShellThatHangs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, ".bash_profile"), []byte("sleep 30\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := LoginShellEnv(ctx, "/bin/bash")
	if err == nil || !strings.Contains(err.Error(), "/bin/bash did not finish") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %s to stop the shell", took)
	}
	if _, err := LoginShellEnv(context.Background(), ""); err == nil {
		t.Fatal("an empty shell was accepted")
	}
}
