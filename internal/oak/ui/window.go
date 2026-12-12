// Package ui is Oak's window, drawn with MyGo's native UI. It reads and
// changes Oak only through the kernel's and the product's services.
package ui

import (
	"context"
	"errors"
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/domain"
)

// newThreadPage is what the window shows in place of a thread while the
// owner starts one.
const newThreadPage = "new"

var (
	fill   = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	muted  = s.Of(s.Padding(12), s.TextColor(s.Palette.TextMuted))
	danger = s.Of(s.TextColor(s.Palette.Danger))
)

// Desktop is what the window asks of the system; tests give their own.
type Desktop struct {
	// ChooseDirectory asks the owner for a directory, "" when they cancel.
	ChooseDirectory func() (string, error)
	// Confirm asks the owner whether to take action, as message says and
	// detail explains.
	Confirm func(message, detail, action string) (bool, error)
}

// App is Oak's window: its view, and what the app around it asks of it.
type App struct {
	services oakapi.Services
	desktop  Desktop
	mu       sync.Mutex
	// show chooses a thread in the view once it is made; until then,
	// shown is the thread it starts on.
	show  func(threadID string)
	shown string
}

// NewApp makes the window of services.
func NewApp(services oakapi.Services, desktop Desktop) *App {
	return &App{services: services, desktop: desktop}
}

// ShowThread has the window show thread id, from any goroutine.
func (a *App) ShowThread(id string) {
	a.mu.Lock()
	show := a.show
	a.shown = id
	a.mu.Unlock()
	if show != nil {
		show(id)
	}
}

// View is the view of the window: the threads in a sidebar, grouped by
// repository, and beside them the thread chosen or the form starting one.
func (a *App) View() {
	m := newModel(a.services)
	c := ui.Current()
	a.mu.Lock()
	page := ui.NewSignal(a.shown)
	a.show = func(id string) { c.Post(func() { page.Set(id) }) }
	a.mu.Unlock()
	ui.OnCleanup(func() {
		a.mu.Lock()
		a.show = nil
		a.mu.Unlock()
	})
	sidebarWidth := ui.NewSignal[float32](260)
	ui.Split(sidebarWidth, func() {
		ui.Column().Style(fill).Children(func() {
			ui.Button("新建线程").OnClick(func() { page.Set(newThreadPage) }).Style(s.Margin(8))
			ui.Show(func() bool { return m.listError.Get() != "" }, func() {
				ui.Text(m.listError).Style(muted)
			})
			threadList(m, a.desktop, page)
		})
	}, func() {
		ui.DynamicOn(page.Get, func(id string) {
			switch id {
			case "":
			case newThreadPage:
				newThreadForm(m, a.desktop, page)
			default:
				threadPane(m, id)
			}
		})
	}).Style(fill)
}

// threadPane shows a thread: a coding thread with the panel of its changes
// and terminal beside the conversation, other threads with the
// conversation alone.
func threadPane(m *model, id string) {
	st := m.thread(id)
	ui.Errored(func(err error, _ func()) {
		ui.Text(err.Error()).Style(muted, danger)
	}, func() {
		ui.Loading(func() {}, func() {
			coded := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (codingThread, error) {
				thread, err := m.services.Coding.Thread(ctx, id)
				if errors.Is(err, domain.ErrCodingThreadNotFound) {
					return codingThread{}, nil
				}
				return codingThread{thread: thread, ok: err == nil}, err
			})
			ui.DynamicOn(func() bool { return coded.Get().ok }, func(ok bool) {
				if !ok {
					conversationPane(m, st)
					return
				}
				panelWidth := ui.NewSignal[float32](520)
				ui.Split(panelWidth, func() { conversationPane(m, st) }, func() {
					codingPanel(m, st, coded.Peek().thread)
				}).Second().Style(fill)
			})
		})
	})
}

// codingThread is what makes a thread a coding thread, when ok.
type codingThread struct {
	thread domain.CodingThread
	ok     bool
}
