package ui

import (
	"context"
	"fmt"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/ycvk/acorn/internal/oak/coding"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// codingPanel is the panel beside a coding thread's conversation: the
// changes in its working directory, and a terminal there.
func codingPanel(m *model, st *threadState, thread domain.CodingThread) {
	tab := ui.NewSignal(0)
	ui.Column().Style(fill).Children(func() {
		ui.Tabs(tab, "差异", "终端").Style(s.Margin(8))
		ui.DynamicOn(tab.Get, func(i int) {
			if i == 0 {
				changesTab(m, st)
				return
			}
			terminalTab(m, st, thread)
		})
	})
}

// changesTab lists the files that differ from the commit the thread began
// at, and below them shows the one chosen, in one column unless the owner
// asks for two. It reads them again as a call succeeds or a run ends, as it
// shows, and on Refresh.
func changesTab(m *model, st *threadState) {
	refreshes := ui.NewSignal(0)
	chosen := ui.NewSignal("")
	layout := ui.NewSignal(0)
	ui.Column().Style(fill).Children(func() {
		ui.Row().Style(s.Gap(8), s.Padding(0, 8), s.Align(s.Center)).Children(func() {
			ui.Button("刷新").OnClick(func() { refreshes.Update(func(n int) int { return n + 1 }) })
			ui.Segmented(layout, "合并", "并排").Label("布局")
		})
		ui.Errored(func(err error, _ func()) {
			ui.Text(err.Error()).Style(muted, danger)
		}, func() {
			version := func() [2]int { return [2]int{st.changed.Get(), refreshes.Get()} }
			changes := ui.NewAsync(version, func(ctx context.Context, _ [2]int) ([]coding.Change, error) {
				return m.services.Coding.Changes(ctx, st.id)
			})
			ui.SplitVertical(ui.NewSignal[float32](140), func() {
				ui.Show(func() bool { return len(changes.Get()) == 0 }, func() {
					ui.Text("没有改动").Style(muted)
				}, func() {
					ui.List(changes, func(c coding.Change) string { return c.Path }, func(c coding.Change, _ ui.ListRow) {
						ui.Text(changeLine(c)).Style(s.NoWrap(true))
					}).Select(chosen).RowLabel(func(c coding.Change) string { return c.Path }).RowStyle(s.Padding(2, 8)).Label("改动的文件").Style(s.Width(s.Fill), s.Grow(1))
				})
			}, func() {
				ui.DynamicOn(func() diffKey { return diffKey{path: chosen.Get(), layout: layout.Get(), version: version()} }, func(key diffKey) {
					if key.path == "" {
						ui.Show(func() bool { return len(changes.Get()) > 0 }, func() {
							ui.Text("选一个文件看它的差异").Style(muted)
						})
						return
					}
					ui.Column().Style(fill).Children(func() {
						ui.Text(key.path).Style(small, s.Padding(4, 8))
						fileDiff(m, st, key.path, key.layout)
					})
				})
			}).Style(fill)
		})
	})
}

// diffKey is what the diff shown is of: a file, in a layout, as the
// thread's files stood at a version.
type diffKey struct {
	path    string
	layout  int
	version [2]int
}

// changeLine is a changed file as the list shows it.
func changeLine(c coding.Change) string {
	status := map[string]string{coding.Added: "新增", coding.Modified: "修改", coding.Deleted: "删除", coding.Untracked: "未跟踪"}[c.Status]
	if c.Binary {
		return fmt.Sprintf("%s  %s  二进制", status, c.Path)
	}
	return fmt.Sprintf("%s  %s  +%d −%d", status, c.Path, c.Added, c.Deleted)
}

// fileDiff shows one file as it was at the commit the thread began at and
// as it is, read-only, in one column or, with layout 1, side by side.
func fileDiff(m *model, st *threadState, path string, layout int) {
	ui.Errored(func(err error, _ func()) {
		ui.Text(err.Error()).Style(muted, danger)
	}, func() {
		diff := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (coding.FileDiff, error) {
			return m.services.Coding.FileDiff(ctx, st.id, path)
		})
		ui.Dynamic(func() {
			d := diff.Get()
			switch {
			case d.Binary:
				ui.Text(path + " 是二进制文件").Style(muted)
			case d.TooLarge:
				ui.Text(fmt.Sprintf("%s 超过 %d MiB，不显示", path, coding.MaxDiffBytes>>20)).Style(muted)
			default:
				language := editor.LanguageFor(path)
				before, after := editor.NewBuffer(d.Old), editor.NewBuffer(d.New)
				before.SetLanguage(language)
				after.SetLanguage(language)
				state := &editor.DiffState{Old: before, New: after, Layout: editor.DiffUnified}
				if layout == 1 {
					state.Layout = editor.DiffSplit
				}
				editor.DiffView(state).Style(s.Grow(1), s.Width(s.Fill))
			}
		})
	})
}

// terminalTab is a terminal in the thread's working directory, opened the
// first time the tab shows and kept while Oak runs. Once its shell exits,
// it says so and opens another on request.
func terminalTab(m *model, st *threadState, thread domain.CodingThread) {
	ui.DynamicOn(st.reopened.Get, func(int) {
		term, err := m.terminal(st, thread.WorkDir)
		if err != nil {
			ui.Text(err.Error()).Style(muted, danger)
			return
		}
		ui.Show(st.exited, func() {
			ui.Row().Style(s.Gap(8), s.Padding(8), s.Align(s.Center)).Children(func() {
				ui.Text("shell 已退出")
				ui.Button("重新打开").OnClick(func() {
					m.closeTerminal(st)
					st.exited.Set(false)
					st.reopened.Update(func(n int) int { return n + 1 })
				})
			})
		}, func() {
			terminal.View(term).Style(s.Width(s.Fill), s.Height(s.Fill)).Focus()
		})
	})
}
