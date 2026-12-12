// Package ui is Oak's window, drawn with MyGo's native UI. It reads and
// changes Oak only through the kernel's and the product's services.
package ui

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	oakapi "github.com/ycvk/acorn/internal/oak/api"
)

var (
	fill  = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	muted = s.Of(s.Padding(12), s.TextColor(s.Palette.TextMuted))
)

// Main is the view of Oak's window: the threads in a sidebar, and beside it
// the one chosen.
func Main(services oakapi.Services) func() {
	return func() {
		m := newModel(services)
		chosen := ui.NewSignal("")
		sidebarWidth := ui.NewSignal[float32](260)
		ui.Split(sidebarWidth, func() {
			ui.Show(func() bool { return m.listError.Get() != "" }, func() {
				ui.Text(m.listError).Style(muted)
			})
			ui.Sidebar(chosen, func() {
				ui.For(m.threads, func(t ThreadItem) string { return t.ID }, func(t ThreadItem) {
					ui.SidebarItem(t.ID, nil, t.Title)
				})
			}).Label("线程").Style(fill)
		}, func() {
			ui.DynamicOn(chosen.Get, func(id string) {
				if id != "" {
					threadPane(m.thread(id))
				}
			})
		}).Style(fill)
	}
}

// threadPane shows a thread: its rows, and why reading it failed.
func threadPane(st *threadState) {
	ui.Column().Style(fill).Children(func() {
		ui.Show(func() bool { return st.failure.Get() != "" }, func() {
			ui.Text(st.failure).Style(muted)
		})
		ui.For(func() []Row { return st.conversation.Get().Rows }, func(r Row) string { return r.Key }, func(r Row) {
			ui.Text(r.Text)
		})
	})
}
