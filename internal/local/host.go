package local

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/textedit"
	"github.com/ycvk/acorn/internal/webaccess"
)

// Host runs the agent's commands and file operations on this computer, as
// the user Acorn runs as. It keeps its own files in dir. Relative paths
// resolve against home, the agent's own directory in dir, and ~ is the
// user's home directory.
type Host struct {
	dir       string
	home      string
	ownerHome string
	// hiddenEnv names the variables of the process's environment that
	// commands do not inherit.
	hiddenEnv []string
	chromium  string
	// renderResolver and renderDial are how the render proxy resolves and
	// connects; nil renderResolver is the system's.
	renderResolver webaccess.Resolver
	renderDial     webaccess.DialFunc
	mcp            *mcpHost
	jobs           *jobs
}

// Config sets up a Host. Dir is the directory the host keeps its own files
// in; it is created when missing. HiddenEnv names the variables commands do
// not inherit, such as those holding the model's keys. Chromium is the
// browser that renders pages; rendering is off when it is unset. Supervisor
// keeps the skill packages' MCP servers running.
type Config struct {
	Dir        string
	HiddenEnv  []string
	Chromium   string
	Supervisor *Supervisor
}

// homeDir is the agent's own directory in the host's directory, where
// commands of a thread without a working directory run.
const homeDir = "home"

func New(cfg Config) (*Host, error) {
	dir := cfg.Dir
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("local directory must be absolute: %q", dir)
	}
	if cfg.Supervisor == nil {
		return nil, errors.New("local supervisor is required")
	}
	ownerHome, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("the user's home directory: %w", err)
	}
	dir = filepath.Clean(dir)
	home := filepath.Join(dir, homeDir)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return nil, fmt.Errorf("local directory: %w", err)
	}
	h := &Host{dir: dir, home: home, ownerHome: ownerHome, hiddenEnv: slices.Clone(cfg.HiddenEnv), chromium: cfg.Chromium}
	if h.jobs, err = newJobs(dir); err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	h.renderDial = dialer.DialContext
	h.mcp = newMCPHost(dir, cfg.Supervisor, h.childEnv)
	return h, nil
}

// Close stops the running jobs and the skill packages' MCP servers and waits
// for them to exit.
func (h *Host) Close() {
	h.jobs.close()
	h.mcp.close()
}

// Dir is the directory the host keeps its own files in.
func (h *Host) Dir() string {
	return h.dir
}

// Home is the agent's own directory, where relative paths resolve.
func (h *Host) Home() string {
	return h.home
}

// ConcernDir is the directory the agent works on a concern in.
func (h *Host) ConcernDir(id string) string {
	return filepath.Join(h.dir, workDir, id)
}

// SubRunScratch is where sub-runs get their scratch directories, one per
// run.
func (h *Host) SubRunScratch() string {
	return filepath.Join(h.dir, subRunsDir)
}

// subRunsDir holds the sub-runs' scratch directories.
const subRunsDir = "sub-runs"

// Exec runs a command to its end or its timeout.
func (h *Host) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	switch {
	case strings.TrimSpace(req.Command) == "":
		return ExecResult{}, errors.New("command is required")
	case req.TimeoutSeconds < 1 || req.TimeoutSeconds > MaxTimeoutSeconds:
		return ExecResult{}, fmt.Errorf("timeout_seconds must be between 1 and %d", MaxTimeoutSeconds)
	case req.MaxOutputBytes < 2 || req.MaxOutputBytes > MaxOutputBytes:
		return ExecResult{}, fmt.Errorf("max_output_bytes must be between 2 and %d", MaxOutputBytes)
	}
	return h.run(ctx, req, nil)
}

// childEnv is the environment of a process the host starts: the process's
// own without the hidden variables, with extra added in name order.
func (h *Host) childEnv(extra map[string]string) []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(h.hiddenEnv, name) {
			env = append(env, kv)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(extra)) {
		env = append(env, name+"="+extra[name])
	}
	return env
}

// shellCommand is command as the host starts it: bash in dir with env, in
// its own process group. Children the command leaves running keep its output
// open; the wait ends with the command itself.
func shellCommand(ctx context.Context, command, dir string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "bash", "-c", command)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

// run kills the command's whole process group on timeout or when the caller
// goes away, so background children cannot outlive the request. env is added
// to the command's environment.
func (h *Host) run(ctx context.Context, req ExecRequest, env map[string]string) (ExecResult, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(req.TimeoutSeconds)*time.Second)
	defer cancel()
	cmd := shellCommand(ctx, req.Command, h.resolve(req.Dir), h.childEnv(env))
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stdout := newCappedBuffer(req.MaxOutputBytes / 2)
	stderr := newCappedBuffer(req.MaxOutputBytes / 2)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return ExecResult{}, fmt.Errorf("start command: %w", err)
	}
	err := cmd.Wait()
	result := ExecResult{
		ExitCode:        cmd.ProcessState.ExitCode(),
		Stdout:          stdout.String(),
		Stderr:          stderr.String(),
		StdoutTruncated: stdout.Truncated(),
		StderrTruncated: stderr.Truncated(),
		TimedOut:        errors.Is(ctx.Err(), context.DeadlineExceeded),
		DurationMS:      time.Since(started).Milliseconds(),
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) && !errors.Is(err, exec.ErrWaitDelay) {
		return ExecResult{}, fmt.Errorf("wait for command: %w", err)
	}
	return result, nil
}

// ReadFile reads a UTF-8 text file. A missing file is fs.ErrNotExist and a
// file that is not text ErrNotText.
func (h *Host) ReadFile(_ context.Context, req ReadRequest) (ReadResult, error) {
	if req.MaxBytes < 1 || req.MaxBytes > MaxOutputBytes {
		return ReadResult{}, fmt.Errorf("max_bytes must be between 1 and %d", MaxOutputBytes)
	}
	path, err := h.requirePath(req.Path)
	if err != nil {
		return ReadResult{}, err
	}
	return readText(path, req.MaxBytes)
}

// Stat reports whether something is at a path; a missing path is no error.
func (h *Host) Stat(_ context.Context, path string) (StatResult, error) {
	path, err := h.requirePath(path)
	if err != nil {
		return StatResult{}, err
	}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return StatResult{Path: path}, nil
	case err != nil:
		return StatResult{}, err
	case info.IsDir():
		return StatResult{Path: path, Exists: true, Dir: true, ModifiedAt: info.ModTime().UTC()}, nil
	default:
		return StatResult{Path: path, Exists: true, Size: info.Size(), ModifiedAt: info.ModTime().UTC()}, nil
	}
}

func readText(path string, maxBytes int) (ReadResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return ReadResult{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return ReadResult{}, err
	}
	if info.IsDir() {
		return ReadResult{}, fmt.Errorf("%s is a directory", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil {
		return ReadResult{}, err
	}
	truncated := info.Size() > int64(len(data))
	data = wholeRunes(data, truncated)
	if !utf8.Valid(data) {
		return ReadResult{}, fmt.Errorf("%s: %w; inspect it with shell", path, ErrNotText)
	}
	return ReadResult{Path: path, Content: string(data), Size: info.Size(), Truncated: truncated}, nil
}

// WriteFile creates or replaces a file, creating its parent directories.
func (h *Host) WriteFile(_ context.Context, req WriteRequest) (WriteResult, error) {
	path, err := h.requirePath(req.Path)
	if err != nil {
		return WriteResult{}, err
	}
	if len(req.Content) > maxWriteBytes {
		return WriteResult{}, fmt.Errorf("content is %d bytes, over the %d bytes write takes", len(req.Content), maxWriteBytes)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return WriteResult{}, err
	}
	if err := os.WriteFile(path, []byte(req.Content), 0o644); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Path: path, Bytes: len(req.Content)}, nil
}

// EditFile changes parts of a UTF-8 text file and replaces it whole, keeping
// its permissions; either every edit applies or the file stays as it was.
func (h *Host) EditFile(_ context.Context, req EditRequest) (EditResult, error) {
	path, err := h.requirePath(req.Path)
	if err != nil {
		return EditResult{}, err
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		return EditResult{}, err
	case info.IsDir():
		return EditResult{}, fmt.Errorf("%s is a directory", path)
	case info.Size() > maxWriteBytes:
		return EditResult{}, fmt.Errorf("%s is %d bytes, over the %d bytes edit takes; change it with shell", path, info.Size(), maxWriteBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return EditResult{}, err
	}
	if !utf8.Valid(data) {
		return EditResult{}, fmt.Errorf("%s: %w; change it with shell", path, ErrNotText)
	}
	text, lines, err := textedit.Apply(string(data), req.Edits)
	if err != nil {
		return EditResult{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := replaceFile(path, []byte(text), info.Mode().Perm()); err != nil {
		return EditResult{}, err
	}
	return EditResult{Path: path, Bytes: len(text), Lines: lines}, nil
}

// replaceFile writes data next to path and renames it over path.
func replaceFile(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(perm), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("replace %s: %w", path, err), os.Remove(tmp.Name()))
	}
	return nil
}

// RenderHTML returns a page's HTML after its scripts ran; allowPrivate lets
// the page load from private addresses.
func (h *Host) RenderHTML(ctx context.Context, target string, allowPrivate bool) (string, error) {
	if h.chromium == "" {
		return "", ErrNoBrowser
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("url must be an http(s) URL: %q", target)
	}
	policy := webaccess.URLPolicy{AllowPrivateNetworks: allowPrivate, Resolver: h.renderResolver}
	return h.dumpDOM(ctx, u.String(), policy, renderTimeout)
}

// renderTimeout bounds rendering one page.
const renderTimeout = 45 * time.Second

// dumpDOM runs a throwaway headless browser with its own profile, so pages
// rendered for watches never see the agent's browser state. The browser
// reaches the network only through a proxy that applies policy to the page,
// its redirects and everything it loads, loopback included; WebRTC sends no
// UDP outside it. A page that asked for an address policy refuses fails.
func (h *Host) dumpDOM(ctx context.Context, target string, policy webaccess.URLPolicy, timeout time.Duration) (string, error) {
	profile, err := os.MkdirTemp("", "acorn-render-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(profile)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	proxy, err := startRenderProxy(ctx, policy, h.renderDial)
	if err != nil {
		return "", err
	}
	budget := strconv.Itoa(int(timeout.Milliseconds() / 2))
	cmd := exec.CommandContext(ctx, h.chromium, "--headless=new", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage",
		"--no-first-run", "--user-data-dir="+profile, "--proxy-server=http://"+proxy.Addr(), "--proxy-bypass-list=<-loopback>",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp", "--virtual-time-budget="+budget, "--dump-dom", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	stdout := newCappedBuffer(maxRenderBytes)
	stderr := newCappedBuffer(4096)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err = cmd.Run()
	if closeErr := proxy.Close(); closeErr != nil {
		return "", fmt.Errorf("render %s: %w", target, closeErr)
	}
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("render %s: timed out after %s", target, timeout)
		}
		return "", fmt.Errorf("render %s: %w: %s", target, err, strings.TrimSpace(stderr.String()))
	}
	if refused := proxy.Refused(); len(refused) > 0 {
		return "", fmt.Errorf("render %s: the page reached for hosts the URL policy refuses: %s", target, strings.Join(refused, ", "))
	}
	if stdout.Truncated() {
		return "", fmt.Errorf("render %s: page is larger than %d bytes", target, maxRenderBytes)
	}
	return stdout.String(), nil
}

func (h *Host) requirePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is required")
	}
	return h.resolve(path), nil
}

// Resolve reads path as a shell in base would: absolute, under the user's
// home directory when it starts with ~, and under base when it is relative
// or empty.
func (h *Host) Resolve(base, path string) string {
	switch {
	case path == "":
		return base
	case path == "~":
		return h.ownerHome
	case strings.HasPrefix(path, "~/"):
		return filepath.Join(h.ownerHome, path[2:])
	case filepath.IsAbs(path):
		return filepath.Clean(path)
	default:
		return filepath.Join(base, path)
	}
}

// resolve reads path as a shell in the agent's own directory would.
func (h *Host) resolve(path string) string {
	return h.Resolve(h.home, path)
}

// cappedBuffer keeps the first and last limit bytes of a stream.
type cappedBuffer struct {
	limit int
	head  []byte
	tail  []byte
	total int64
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.total += int64(len(p))
	rest := p
	if room := b.limit/2 - len(b.head); room > 0 {
		n := min(room, len(rest))
		b.head = append(b.head, rest[:n]...)
		rest = rest[n:]
	}
	b.tail = append(b.tail, rest...)
	if keep := b.limit - b.limit/2; len(b.tail) > 2*keep {
		b.tail = append(b.tail[:0:0], b.tail[len(b.tail)-keep:]...)
	}
	return len(p), nil
}

func (b *cappedBuffer) Truncated() bool {
	return b.total > int64(b.limit)
}

func (b *cappedBuffer) String() string {
	if !b.Truncated() {
		return string(b.head) + string(b.tail)
	}
	keep := b.limit - b.limit/2
	tail := b.tail[len(b.tail)-keep:]
	omitted := b.total - int64(len(b.head)) - int64(len(tail))
	return strings.ToValidUTF8(string(b.head), "") +
		fmt.Sprintf("\n[... %d bytes omitted ...]\n", omitted) +
		strings.ToValidUTF8(string(tail), "")
}
