package ui

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/coding"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// otherThreads names the group of threads in no repository.
const otherThreads = "其他"

// threadGroup is the threads of one repository, as the sidebar groups them.
type threadGroup struct {
	Repo    string
	Threads []ThreadItem
}

// groupThreads groups items by repository in the order the first of each
// comes, with the threads in none last.
func groupThreads(items []ThreadItem) []threadGroup {
	var groups []threadGroup
	at := map[string]int{}
	for _, item := range items {
		repo := item.Repo
		if repo == "" {
			repo = otherThreads
		}
		i, ok := at[repo]
		if !ok {
			i = len(groups)
			at[repo] = i
			groups = append(groups, threadGroup{Repo: repo})
		}
		groups[i].Threads = append(groups[i].Threads, item)
	}
	if i, ok := at[otherThreads]; ok && i != len(groups)-1 {
		others := groups[i]
		groups = append(append(groups[:i:i], groups[i+1:]...), others)
	}
	return groups
}

// statusText is the mark a thread's status has in the list.
func statusText(status ThreadStatus) string {
	switch status {
	case ThreadRunning:
		return "在跑"
	case ThreadWaiting:
		return "等你"
	case ThreadFailed:
		return "失败"
	}
	return ""
}

// threadList is the sidebar: the threads grouped by repository. Choosing a
// thread shows it on page; its menu deletes it.
func threadList(m *model, desktop Desktop, page *ui.Signal[string]) {
	c := ui.Current()
	ui.Sidebar(page, func() {
		ui.For(func() []threadGroup { return groupThreads(m.threads.Get()) }, func(g threadGroup) string { return g.Repo }, func(g threadGroup) {
			ui.SidebarSection(g.Repo, nil, func() {
				for _, item := range g.Threads {
					ui.SidebarItem(item.ID, nil, item.Title).Children(func() {
						if mark := statusText(item.Status); mark != "" {
							ui.Badge(mark)
						}
					}).ContextMenu(func(menu *ui.Menu) {
						menu.Item("删除线程").OnClick(func() {
							go func() {
								err := m.deleteThread(item, desktop)
								c.Post(func() {
									if err != nil {
										c.Toast(err.Error())
										return
									}
									if st, ok := m.opened[item.ID]; ok {
										m.closeTerminal(st)
									}
									delete(m.opened, item.ID)
									if page.Peek() == item.ID {
										page.Set("")
									}
									m.reloadList()
								})
							}()
						})
					})
				}
			})
		})
	}).Label("线程").Style(s.Width(s.Fill), s.Grow(1))
}

// deleteThread asks the owner to confirm, then deletes the thread and its
// worktree; a deletion the owner says no to is no error.
func (m *model) deleteThread(item ThreadItem, desktop Desktop) error {
	detail := "对话和它的记录会一起删除。"
	coded, err := m.services.Coding.Thread(m.ctx, item.ID)
	switch {
	case err == nil && coded.Mode == domain.CodingWorktree:
		detail = fmt.Sprintf("工作树 %s 会删除，里面没有提交的改动也随之删除；分支 %s 留下。", coded.WorkDir, coded.Branch)
	case err == nil:
		detail = fmt.Sprintf("仓库 %s 的检出不受影响。", coded.Repo)
	case !errors.Is(err, domain.ErrCodingThreadNotFound):
		return err
	}
	ok, err := desktop.Confirm(fmt.Sprintf("删除线程「%s」？", item.Title), detail, "删除")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	return m.services.Coding.DeleteThread(m.ctx, item.ID)
}

// newThreadForm starts a coding thread: in a repository the owner chooses,
// checked as they choose it, in a worktree of its own or the checkout, with
// the owner's first message.
func newThreadForm(m *model, desktop Desktop, page *ui.Signal[string]) {
	c := ui.Current()
	repo := ui.NewSignal(coding.Repo{})
	mode := ui.NewSignal(0)
	first := ui.NewSignal("")
	// repoProblem is why the directory chosen last was refused, and
	// startProblem why the thread did not start; each shows by its control.
	repoProblem := ui.NewSignal("")
	startProblem := ui.NewSignal("")
	busy := ui.NewSignal(false)
	ui.Column().Style(s.Width(s.Fill), s.Padding(24), s.Gap(12)).Children(func() {
		ui.Text("新线程").Style(s.FontSize(20), s.FontWeight(s.Bold))
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Button("选择仓库…").OnClick(func() {
				go func() {
					dir, err := desktop.ChooseDirectory()
					var chosen coding.Repo
					if err == nil && dir != "" {
						chosen, err = m.services.Coding.Repository(m.ctx, dir)
					}
					c.Post(func() {
						switch {
						case err != nil:
							repoProblem.Set(repoError(dir, err))
						case dir != "":
							repo.Set(chosen)
							repoProblem.Set("")
						}
					})
				}()
			})
			ui.Text(func() string { return repoLine(repo.Get()) }).Style(s.TextColor(s.Palette.TextMuted))
		})
		ui.Show(func() bool { return repoProblem.Get() != "" }, func() {
			ui.Text(repoProblem).Style(danger)
		})
		ui.Segmented(mode, "新建工作树", "在当前检出里").Label("工作方式")
		ui.TextArea(first).Lines(4, 12).Placeholder("要做什么").Label("第一条消息").Style(s.Width(s.Fill))
		ui.Show(func() bool { return startProblem.Get() != "" }, func() {
			ui.Text(startProblem).Style(danger)
		})
		ui.PrimaryButton("开始").Disabled(func() bool {
			return busy.Get() || repo.Get().Top == "" || strings.TrimSpace(first.Get()) == ""
		}).OnClick(func() {
			busy.Set(true)
			dir, here, text := repo.Peek().Top, mode.Peek() == 1, strings.TrimSpace(first.Peek())
			go func() {
				id, err := m.openThread(dir, here, text)
				c.Post(func() {
					busy.Set(false)
					if id != "" {
						m.reloadList()
						page.Set(id)
					}
					switch {
					case err != nil && id != "":
						startProblem.Set("线程已经建好，第一条消息没有发出去：" + err.Error())
					case err != nil:
						startProblem.Set(repoError(dir, err))
					}
				})
			}()
		})
	})
}

// repoLine names the repository chosen and the branch a thread starts from.
func repoLine(repo coding.Repo) string {
	switch {
	case repo.Top == "":
		return "还没有选仓库"
	case repo.Branch == "":
		return repo.Top
	}
	return repo.Top + "（" + repo.Branch + "）"
}

// repoError says why a thread cannot start in dir, and what to do about the
// two reasons the owner can mend.
func repoError(dir string, err error) string {
	switch {
	case errors.Is(err, coding.ErrNotRepository):
		return dir + " 不在 git 仓库里，换一个仓库里的目录"
	case errors.Is(err, coding.ErrNoCommit):
		return dir + " 的仓库还没有提交，先提交一次再开线程"
	}
	return err.Error()
}

// openThread opens a coding thread in dir, titled by the first line of
// text, and sends text in it. It returns the thread once it is made, also
// when sending failed.
func (m *model) openThread(dir string, here bool, text string) (string, error) {
	title, _, _ := strings.Cut(text, "\n")
	if runes := []rune(title); len(runes) > 48 {
		title = string(runes[:48])
	}
	opened, err := m.services.Coding.OpenThread(m.ctx, oakapi.OpenThreadRequest{Repo: dir, Here: here, Title: title})
	if err != nil {
		return "", err
	}
	if _, err := m.services.Runs.SendMessage(m.ctx, opened.Thread.ID, text, nil, newClientID()); err != nil {
		return opened.Thread.ID, err
	}
	return opened.Thread.ID, nil
}

// newClientID names one send of the owner's, so that a send repeated is not
// taken twice.
func newClientID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
