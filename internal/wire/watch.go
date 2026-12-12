package wire

import (
	"context"
	"fmt"
	"strings"

	"github.com/ycvk/acorn/internal/config"
	oakstore "github.com/ycvk/acorn/internal/oak/store"
	"github.com/ycvk/acorn/internal/oak/watch"
	"github.com/ycvk/acorn/internal/webaccess"
	"github.com/ycvk/acorn/internal/workstation"
)

const defaultGitHubAPI = "https://api.github.com"

// buildWebFetcher fetches under the configured outbound policy, for watches,
// feed discovery and the pages of news issues. The owner's RSSHub is reached
// even on a loopback or private address.
func buildWebFetcher(cfg *config.Config) (*webaccess.FetchService, webaccess.URLPolicy, error) {
	webCfg := cfg.WebAccess
	policy := webaccess.URLPolicy{AllowPrivateNetworks: webCfg.AllowPrivateNetworks}
	if base := strings.TrimSpace(cfg.Watch.RSSHubBaseURL); base != "" {
		policy.Trusted = []string{base}
	}
	fetcher, err := webaccess.NewFetchService(webaccess.FetchConfig{
		UserAgent:        webaccess.UserAgent,
		Timeout:          webaccess.FetchTimeout,
		MaxResponseBytes: webaccess.MaxResponseBytes,
		Policy:           policy,
	})
	if err != nil {
		return nil, policy, fmt.Errorf("watch fetcher: %w", err)
	}
	return fetcher, policy, nil
}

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
// share. The workstation's browser renders web_rendered watches when a
// workstation is configured; client is nil otherwise.
func buildWatchChecker(cfg *config.Config, db *oakstore.Store, fetcher *webaccess.FetchService, policy webaccess.URLPolicy, client *workstation.Client, options buildOptions) (*watch.Checker, error) {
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
	if client != nil {
		checkerCfg.Renderer = policyRenderer{policy: policy, renderer: client}
	}
	return watch.NewChecker(checkerCfg)
}
