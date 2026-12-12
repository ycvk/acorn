// Package ui is Oak's window, drawn with MyGo's native UI. It reads and
// changes Oak only through the kernel's and the product's services.
package ui

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/internal/api"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
)

// maxListedThreads bounds the threads the sidebar lists, newest first.
const maxListedThreads = 200

var (
	fill  = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	muted = s.Of(s.Padding(12), s.TextColor(s.Palette.TextMuted))
)

// Main is the view of Oak's window: the threads in a sidebar, and beside it
// the one chosen.
func Main(services oakapi.Services) func() {
	return func() {
		chosen := ui.NewSignal("")
		sidebarWidth := ui.NewSignal[float32](260)
		ui.Split(sidebarWidth, func() {
			ui.Errored(func(err error, reset func()) {
				ui.Text(err.Error()).Style(muted)
			}, func() {
				threads := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) ([]api.Thread, error) {
					return services.Threads.ListThreads(ctx, maxListedThreads)
				})
				ui.Sidebar(chosen, func() {
					ui.For(threads, func(t api.Thread) string { return t.ID }, func(t api.Thread) {
						ui.SidebarItem(t.ID, nil, threadTitle(t))
					})
				}).Label("线程").Style(fill)
			})
		}, func() {}).Style(fill)
	}
}

// threadTitle is how a thread is named in the window.
func threadTitle(t api.Thread) string {
	if t.Title == "" {
		return "无标题"
	}
	return t.Title
}
