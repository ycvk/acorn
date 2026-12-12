package wire

import (
	"context"
	"strings"

	"github.com/ycvk/acorn/internal/local"
	oakconfig "github.com/ycvk/acorn/internal/oak/config"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/oak/watch"
	"github.com/ycvk/acorn/internal/webaccess"
)

const defaultGitHubAPI = "https://api.github.com"

// newsPages reads the page of a news issue as Markdown.
type newsPages struct{ fetcher *webaccess.FetchService }

func (p newsPages) ReadPage(ctx context.Context, url string) (string, error) {
	result, err := p.fetcher.Fetch(ctx, webaccess.FetchRequest{URL: url, ExtractMode: webaccess.ExtractionModeAuto})
	if err != nil {
		return "", err
	}
	return result.Extracted.Markdown, nil
}

// buildWatchChecker builds the checker the scheduler and the watch tools
// share. The host's browser renders web_rendered watches when
// runtime.chromium is set.
func buildWatchChecker(cfg *oakconfig.Config, db *oakstore.Store, fetcher *webaccess.FetchService, policy webaccess.URLPolicy, host *local.Host, options buildOptions) (*watch.Checker, error) {
	githubAPI := defaultGitHubAPI
	if options.githubAPI != "" {
		githubAPI = options.githubAPI
	}
	checkerCfg := watch.Config{
		Store:         db,
		Fetcher:       fetcher,
		Clock:         options.clock,
		RSSHubBaseURL: strings.TrimSpace(cfg.Watch.RSSHubBaseURL),
		GitHubAPI:     githubAPI,
		GitHubToken:   strings.TrimSpace(cfg.Watch.GitHubToken),
	}
	if cfg.Runtime.Chromium != "" {
		checkerCfg.Renderer = policyRenderer{policy: policy, renderer: host}
	}
	return watch.NewChecker(checkerCfg)
}

// policyRenderer checks a watch target against the shared URL policy before
// the host's browser renders it under the same policy.
type policyRenderer struct {
	policy   webaccess.URLPolicy
	renderer *local.Host
}

func (r policyRenderer) RenderHTML(ctx context.Context, target string) (string, error) {
	if _, err := r.policy.Validate(ctx, target); err != nil {
		return "", err
	}
	return r.renderer.RenderHTML(ctx, target, r.policy.AllowPrivateNetworks)
}
