package local

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// shellOwnVariables describe the shell process that reported the
// environment, not the owner's environment.
var shellOwnVariables = map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}

// LoginShellEnv runs shell once as a login, interactive shell, as Terminal
// starts it, and returns the environment its startup files leave: the
// variables an app started from the Finder lacks, such as the PATH that
// reaches Homebrew. What the startup files print is left out. The shell
// leads a session of its own, without the caller's controlling terminal. ctx
// bounds the run; a shell still running when it ends is killed with
// everything it started.
func LoginShellEnv(ctx context.Context, shell string) (map[string]string, error) {
	if strings.TrimSpace(shell) == "" {
		return nil, errors.New("login shell: SHELL is not set")
	}
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return nil, err
	}
	marker := "acorn-env-" + hex.EncodeToString(random)
	cmd := exec.CommandContext(ctx, shell, "-l", "-i", "-c", "printf '%s' "+marker+"; command env -0; printf '%s' "+marker)
	// A terminal stops an interactive shell outside its foreground process
	// group; a session leader also leads the group Cancel kills.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("login shell %s did not finish: %w; check its startup files", shell, ctx.Err())
		}
		return nil, fmt.Errorf("login shell %s: %w: %s", shell, err, strings.TrimSpace(stderr.String()))
	}
	parts := strings.Split(stdout.String(), marker)
	if len(parts) != 3 {
		return nil, fmt.Errorf("login shell %s printed no environment: %s", shell, strings.TrimSpace(stderr.String()))
	}
	env := map[string]string{}
	for _, entry := range strings.Split(parts[1], "\x00") {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" || shellOwnVariables[name] {
			continue
		}
		env[name] = value
	}
	return env, nil
}
