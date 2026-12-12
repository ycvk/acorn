package ui

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/internal/api"
	oakapi "github.com/ycvk/acorn/internal/oak/api"
	"github.com/ycvk/acorn/internal/oak/domain"
)

const (
	// maxListedThreads bounds the threads the sidebar lists, newest first.
	maxListedThreads = 200
	// maxShownMessages bounds the messages a thread shows, newest last.
	maxShownMessages = 500
	// maxPendingActions bounds the pending actions read for the list.
	maxPendingActions = 200
	// listRefreshInterval is how often the thread list is read again.
	listRefreshInterval = 2 * time.Second
)

// ThreadStatus is where a thread stands in the list.
type ThreadStatus int

const (
	ThreadIdle ThreadStatus = iota
	ThreadRunning
	ThreadWaiting
	ThreadFailed
)

// ThreadItem is a thread as the list shows it: Repo is the name of its
// repository, empty for a thread in none, and RunID its latest run.
type ThreadItem struct {
	ID     string
	Title  string
	Repo   string
	Status ThreadStatus
	RunID  string
}

// ThreadItems are threads as the list shows them: a thread with an action
// pending waits for the owner whatever its run does.
func ThreadItems(threads []api.Thread, pending []api.PendingActionSummary, coding []domain.CodingThread) []ThreadItem {
	repos := map[string]string{}
	for _, thread := range coding {
		repos[thread.ThreadID] = filepath.Base(thread.Repo)
	}
	waiting := map[string]bool{}
	for _, action := range pending {
		waiting[action.ThreadID] = true
	}
	items := make([]ThreadItem, 0, len(threads))
	for _, thread := range threads {
		item := ThreadItem{ID: thread.ID, Title: threadTitle(thread), Repo: repos[thread.ID], RunID: thread.LatestRunID}
		switch {
		case waiting[thread.ID] || thread.State == "interrupted":
			item.Status = ThreadWaiting
		case thread.State == "running":
			item.Status = ThreadRunning
		case thread.State == "failed":
			item.Status = ThreadFailed
		}
		items = append(items, item)
	}
	return items
}

// threadTitle is how a thread is named in the window.
func threadTitle(t api.Thread) string {
	if t.Title == "" {
		return "无标题"
	}
	return t.Title
}

// model is what the window shows, kept in signals: the thread list and
// the threads opened. Its goroutines read the services and change the
// signals through post, on the main thread; they end with ctx.
type model struct {
	services oakapi.Services
	ctx      context.Context
	post     func(func())
	after    func(time.Duration, func()) func()
	threads  *ui.Signal[[]ThreadItem]
	// listError is why the list could not be read, empty once it was.
	listError *ui.Signal[string]
	opened    map[string]*threadState
}

// threadState is a thread the window opened. Its signals hold its rows and
// latest run, the actions that wait for the owner, the owner's messages
// that wait for its run, the draft, and why reading it failed.
type threadState struct {
	id           string
	conversation *ui.Signal[Conversation]
	pending      *ui.Signal[[]api.PendingActionSummary]
	queued       *ui.Signal[[]api.QueuedMessage]
	draft        *ui.Signal[string]
	failure      *ui.Signal[string]
	// changed counts the calls that succeeded and the runs that ended, for
	// what shows the thread's files to read them again.
	changed *ui.Signal[int]
	// following is set while a goroutine follows the thread's runs, and
	// again when a run started meanwhile, so it looks once more.
	following bool
	again     bool
	// parts holds, by what it shows, whether a part of the conversation
	// that opens on request is open.
	parts map[string]*ui.Signal[bool]
	// term is the thread's terminal once opened; exited says its shell
	// ended, and reopened counts the times the owner opened it again.
	term     *terminal.Terminal
	exited   *ui.Signal[bool]
	reopened *ui.Signal[int]
}

// newModel makes the window's model in the view being made, and starts
// reading the list. Its goroutines end as the view goes.
func newModel(services oakapi.Services) *model {
	c := ui.Current()
	ctx, cancel := context.WithCancel(context.Background())
	m := &model{
		services:  services,
		ctx:       ctx,
		post:      c.Post,
		after:     c.After,
		threads:   ui.NewSignalFunc([]ThreadItem(nil), slices.Equal),
		listError: ui.NewSignal(""),
		opened:    map[string]*threadState{},
	}
	ui.OnCleanup(func() {
		cancel()
		for _, st := range m.opened {
			m.closeTerminal(st)
		}
	})
	m.refreshList()
	return m
}

// terminal is the thread's terminal, opened in dir the first time: the
// owner's login shell, kept until the thread goes or Oak quits.
func (m *model) terminal(st *threadState, dir string) (*terminal.Terminal, error) {
	if st.term != nil {
		return st.term, nil
	}
	term, err := terminal.New(terminal.Options{Dir: dir, OnExit: func(int) {
		m.post(func() { st.exited.Set(true) })
	}})
	if err != nil {
		return nil, err
	}
	st.term = term
	return term, nil
}

// closeTerminal closes the thread's terminal, if it has one.
func (m *model) closeTerminal(st *threadState) {
	if st.term == nil {
		return
	}
	if err := st.term.Close(); err != nil {
		st.failure.Set(err.Error())
	}
	st.term = nil
}

// refreshList reads the list now, and again every listRefreshInterval.
func (m *model) refreshList() {
	m.readListThen(func() {
		if m.ctx.Err() == nil {
			m.after(listRefreshInterval, m.refreshList)
		}
	})
}

// reloadList reads the list now, as after the owner changed it.
func (m *model) reloadList() {
	m.readListThen(func() {})
}

// readListThen reads the list off the main thread, then sets it and calls
// then on the main thread. An opened thread whose latest run is not the one
// it follows, as a run something else started, is followed.
func (m *model) readListThen(then func()) {
	go func() {
		items, err := m.readList()
		m.post(func() {
			if err != nil {
				m.listError.Set(err.Error())
			} else {
				m.listError.Set("")
				m.threads.Set(items)
			}
			for _, item := range items {
				if st, ok := m.opened[item.ID]; ok && item.RunID != st.conversation.Peek().RunID {
					m.follow(st)
				}
			}
			then()
		})
	}()
}

func (m *model) readList() ([]ThreadItem, error) {
	threads, err := m.services.Threads.ListThreads(m.ctx, maxListedThreads)
	if err != nil {
		return nil, err
	}
	pending, err := m.services.PendingAction.List(m.ctx, maxPendingActions)
	if err != nil {
		return nil, err
	}
	coding, err := m.services.Coding.Threads(m.ctx)
	if err != nil {
		return nil, err
	}
	return ThreadItems(threads, pending, coding), nil
}

// thread is the state of thread id, read and followed the first time it is
// asked for.
func (m *model) thread(id string) *threadState {
	if st, ok := m.opened[id]; ok {
		return st
	}
	st := &threadState{
		id:           id,
		conversation: ui.NewSignalFunc(Conversation{}, nil),
		pending:      ui.NewSignalFunc([]api.PendingActionSummary(nil), nil),
		queued:       ui.NewSignalFunc([]api.QueuedMessage(nil), nil),
		draft:        ui.NewSignal(""),
		failure:      ui.NewSignal(""),
		changed:      ui.NewSignal(0),
		parts:        map[string]*ui.Signal[bool]{},
		exited:       ui.NewSignal(false),
		reopened:     ui.NewSignal(0),
	}
	m.opened[id] = st
	m.follow(st)
	return st
}

// open is whether the part of the conversation named key is open, closed
// until the owner opens it.
func (st *threadState) open(key string) *ui.Signal[bool] {
	if _, ok := st.parts[key]; !ok {
		st.parts[key] = ui.NewSignal(false)
	}
	return st.parts[key]
}

// follow starts a goroutine following the thread's runs, or has the one
// going look again before it ends.
func (m *model) follow(st *threadState) {
	if st.following {
		st.again = true
		return
	}
	st.following = true
	c := st.conversation.Peek()
	go m.followRuns(st, c.RunID, c.Seq)
}

// followRuns follows the thread's latest run from seq, when it is runID,
// then each run that starts after it, settling the rows once each ends.
// The first time, with no run yet, it reads the thread's messages.
func (m *model) followRuns(st *threadState, runID string, seq int64) {
	err := func() error {
		followed := false
		for {
			thread, err := m.services.Threads.GetThread(m.ctx, st.id)
			if err != nil {
				return err
			}
			latest := thread.LatestRunID
			if latest == runID && followed {
				return nil
			}
			if latest != runID || runID == "" {
				messages, err := m.services.Threads.ListMessages(m.ctx, st.id, maxShownMessages)
				if err != nil {
					return err
				}
				m.post(func() { st.conversation.Set(NewConversation(st.conversation.Peek(), messages, latest)) })
				runID, seq = latest, 0
			}
			followed = true
			if runID == "" {
				return m.refreshActions(st)
			}
			if err := m.services.Events.Follow(m.ctx, runID, seq, func(event api.RunEvent) error {
				seq = event.Seq
				m.post(func() { m.apply(st, event) })
				return nil
			}); err != nil {
				return err
			}
			messages, err := m.services.Threads.ListMessages(m.ctx, st.id, maxShownMessages)
			if err != nil {
				return err
			}
			m.post(func() { st.conversation.Set(Settle(st.conversation.Peek(), messages)) })
			if err := m.refreshActions(st); err != nil {
				return err
			}
		}
	}()
	m.post(func() {
		if err != nil && !errors.Is(err, context.Canceled) {
			st.failure.Set(err.Error())
		}
		st.following = false
		if st.again && m.ctx.Err() == nil {
			st.again = false
			m.follow(st)
		}
	})
}

// apply takes one event of the thread's run in, on the main thread, and
// reads again what it changed: the actions pending, the messages queued.
func (m *model) apply(st *threadState, event api.RunEvent) {
	c, err := Apply(st.conversation.Peek(), event)
	if err != nil {
		st.failure.Set(err.Error())
		return
	}
	st.conversation.Set(c)
	switch event.Data.(type) {
	case api.ToolCallData, api.RunCompletedData, api.RunFailedData:
		if event.Type != "tool.call.started" && event.Type != "tool.call.failed" {
			st.changed.Update(func(n int) int { return n + 1 })
		}
	}
	switch event.Data.(type) {
	case api.ToolApprovalData, api.OperatorQuestionData, api.ElicitationData, api.RunInputData, api.RunInterruptedData:
		go func() {
			if err := m.refreshActions(st); err != nil && !errors.Is(err, context.Canceled) {
				m.post(func() { st.failure.Set(err.Error()) })
			}
		}()
	}
}

// refreshActions reads the thread's pending actions and queued messages,
// off the main thread.
func (m *model) refreshActions(st *threadState) error {
	all, err := m.services.PendingAction.List(m.ctx, maxPendingActions)
	if err != nil {
		return err
	}
	var pending []api.PendingActionSummary
	for _, action := range all {
		if action.ThreadID == st.id {
			pending = append(pending, action)
		}
	}
	queued, err := m.services.Threads.QueuedMessages(m.ctx, st.id)
	if err != nil {
		return err
	}
	m.post(func() {
		st.pending.Set(pending)
		st.queued.Set(queued)
	})
	return nil
}
