// Package watch follows the owner's sources: it fetches a watch, turns what it
// finds into items, and records the items not seen before. It never calls the
// model; the wake scheduler decides what new items lead to.
package watch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/oak/domain"
	"github.com/ycvk/acorn/internal/webaccess"
)

const (
	// MinInterval is the shortest time between two checks of a watch.
	MinInterval = 15 * time.Minute
	// FailingAfter consecutive failures mark a watch failing.
	FailingAfter = 5
	maxBackoff   = 24 * time.Hour
	summaryRunes = 300
	snapshotMax  = 4000
)

// Fetcher gets a URL under the outbound URL policy.
type Fetcher interface {
	FetchRaw(ctx context.Context, rawURL string, headers map[string]string) (webaccess.RawResult, error)
}

// Renderer returns a page's HTML after scripts ran.
type Renderer interface {
	RenderHTML(ctx context.Context, rawURL string) (string, error)
}

// Config holds the checker's dependencies. Renderer is optional: without it
// web_rendered watches are unavailable. RSSHubBaseURL is optional: without
// it rsshub:/ targets are unavailable.
type Config struct {
	Store         domain.WatchStore
	Fetcher       Fetcher
	Renderer      Renderer
	Clock         func() time.Time
	RSSHubBaseURL string
	GitHubAPI     string
	GitHubToken   string
}

// Fetched is what one fetch of a watch found.
type Fetched struct {
	// Items are feed entries, releases or issues.
	Items []domain.WatchItem
	// Snapshot is the selected page content of web watches.
	Snapshot string
}

// Result is a watch after a check and the items it found for the first time.
// Items present at a watch's first check are baseline and not in New.
type Result struct {
	Watch    domain.Watch
	New      []domain.WatchItem
	Baseline int
}

// Checker fetches watches and records what they found.
type Checker struct {
	cfg Config
}

func NewChecker(cfg Config) (*Checker, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("watch checker: Store is required")
	case cfg.Fetcher == nil:
		return nil, errors.New("watch checker: Fetcher is required")
	case cfg.Clock == nil:
		return nil, errors.New("watch checker: Clock is required")
	case cfg.GitHubAPI == "":
		return nil, errors.New("watch checker: GitHubAPI is required")
	}
	return &Checker{cfg: cfg}, nil
}

var (
	githubRepo     = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	packageTrigger = regexp.MustCompile(`^[^/\s]+/[^/\s]+$`)
)

// Validate reports why a watch of kind on target with selector cannot be
// followed, or nil.
func (c *Checker) Validate(kind domain.WatchKind, target, selector string) error {
	switch kind {
	case domain.WatchRSS:
		if strings.HasPrefix(target, "rsshub:") {
			if c.cfg.RSSHubBaseURL == "" {
				return errors.New("rsshub: targets need watch.rsshub_base_url; deploy RSSHub and set it in the config")
			}
			return nil
		}
		return httpURL(target)
	case domain.WatchGitHub:
		if !githubRepo.MatchString(target) {
			return fmt.Errorf("github target %q must be owner/repo", target)
		}
		if selector != "releases" && selector != "issues" {
			return fmt.Errorf("github selector %q must be releases or issues", selector)
		}
		return nil
	case domain.WatchWebRendered:
		if c.cfg.Renderer == nil {
			return errors.New("web_rendered watches need the workstation's browser; set workstation.url in the config")
		}
		fallthrough
	case domain.WatchWeb:
		if err := httpURL(target); err != nil {
			return err
		}
		return validateSelector(selector)
	case domain.WatchTrigger:
		if !packageTrigger.MatchString(target) {
			return fmt.Errorf("trigger target %q must be skill/trigger", target)
		}
		return nil
	default:
		return fmt.Errorf("unknown watch kind %q; use rss, github, web, web_rendered or trigger", kind)
	}
}

// Fetch gets a watch's source without recording anything.
func (c *Checker) Fetch(ctx context.Context, w domain.Watch) (Fetched, error) {
	if err := c.Validate(w.Kind, w.Target, w.Selector); err != nil {
		return Fetched{}, err
	}
	switch w.Kind {
	case domain.WatchTrigger:
		return Fetched{}, fmt.Errorf("watch #%d gets its items from trigger %s and is not fetched", w.ID, w.Target)
	case domain.WatchRSS:
		return c.fetchFeed(ctx, w)
	case domain.WatchGitHub:
		return c.fetchGitHub(ctx, w)
	default:
		return c.fetchPage(ctx, w)
	}
}

// Check fetches a watch and records the outcome: new items, the next check
// time, and on failure the error with backoff. A fetch failure is returned
// after it is recorded. When the watch changed during the check, nothing is
// recorded and the error is domain.ErrWatchChanged.
func (c *Checker) Check(ctx context.Context, w domain.Watch) (Result, error) {
	fetched, err := c.Fetch(ctx, w)
	if err != nil {
		return c.recordFailure(ctx, w, err)
	}
	return c.Apply(ctx, w, fetched)
}

// Apply records a successful fetch of w.
func (c *Checker) Apply(ctx context.Context, w domain.Watch, fetched Fetched) (Result, error) {
	now := c.cfg.Clock()
	first := w.LastCheckedAt.IsZero()
	checked := w
	items := fetched.Items
	if w.Kind == domain.WatchWeb || w.Kind == domain.WatchWebRendered {
		if fetched.Snapshot == "" {
			return c.recordFailure(ctx, w, errors.New("the page or selector produced no text"))
		}
		items = nil
		if !first && fetched.Snapshot != w.Snapshot {
			items = []domain.WatchItem{changeItem(w, fetched.Snapshot)}
		}
		checked.Snapshot = fetched.Snapshot
	}
	status := domain.WatchItemPending
	if first {
		status = domain.WatchItemBaseline
	}
	for i := range items {
		items[i].WatchID, items[i].Status, items[i].SeenAt = w.ID, status, now
	}
	checked.LastCheckedAt, checked.NextCheckAt, checked.UpdatedAt = now, now.Add(w.Interval), now
	checked.Failures, checked.LastError = 0, ""
	if w.Status == domain.WatchFailing {
		checked.Status = domain.WatchActive
	}
	added, err := c.record(ctx, w, checked, items)
	if err != nil {
		return Result{Watch: w}, err
	}
	if first {
		return Result{Watch: checked, Baseline: len(added)}, nil
	}
	return Result{Watch: checked, New: added}, nil
}

func (c *Checker) recordFailure(ctx context.Context, w domain.Watch, cause error) (Result, error) {
	now := c.cfg.Clock()
	checked := w
	checked.Failures++
	checked.LastError = cause.Error()
	checked.LastCheckedAt, checked.UpdatedAt = now, now
	checked.NextCheckAt = now.Add(Backoff(w.Interval, checked.Failures))
	if checked.Failures >= FailingAfter && w.Status == domain.WatchActive {
		checked.Status = domain.WatchFailing
	}
	if _, err := c.record(ctx, w, checked, nil); err != nil {
		return Result{Watch: w}, errors.Join(cause, fmt.Errorf("record failure: %w", err))
	}
	return Result{Watch: checked}, fmt.Errorf("watch #%d %s: %w", w.ID, w.Name, cause)
}

// record writes the check fields of checked, a check of from, with its items.
func (c *Checker) record(ctx context.Context, from, checked domain.Watch, items []domain.WatchItem) ([]domain.WatchItem, error) {
	return c.cfg.Store.RecordWatchCheck(ctx, from, domain.WatchCheck{
		At: checked.LastCheckedAt, NextCheckAt: checked.NextCheckAt, Status: checked.Status,
		Failures: checked.Failures, LastError: checked.LastError, Snapshot: checked.Snapshot, Items: items,
	})
}

// ItemSummary bounds an item's summary as the summaries of fetched items
// are bounded.
func ItemSummary(s string) string {
	return truncate(s, summaryRunes)
}

// Backoff doubles the interval per consecutive failure, up to a day.
func Backoff(interval time.Duration, failures int) time.Duration {
	wait := interval
	for range failures {
		wait *= 2
		if wait >= maxBackoff {
			return maxBackoff
		}
	}
	return wait
}

// changeItem describes a page snapshot that differs from the last one. The key
// covers both snapshots so a value returning to an earlier one is new again.
func changeItem(w domain.Watch, snapshot string) domain.WatchItem {
	return domain.WatchItem{
		Key:     hashKey(w.Snapshot + "\x00" + snapshot),
		Title:   w.Name + " changed",
		URL:     w.Target,
		Summary: "Before: " + truncate(w.Snapshot, 200) + "\nNow: " + truncate(snapshot, 200),
	}
}

func hashKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

func httpURL(target string) error {
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("target %q must be an http(s) URL", target)
	}
	return nil
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
