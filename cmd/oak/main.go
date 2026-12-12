// Command oak is Oak, the desktop app: threads in the owner's git
// repositories, worked on by the agent on this Mac.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"
	_ "time/tzdata" // CGO-free builds may run on hosts without zoneinfo.

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"github.com/ycvk/acorn/internal/config"
	"github.com/ycvk/acorn/internal/local"
	oakui "github.com/ycvk/acorn/internal/oak/ui"
	"github.com/ycvk/acorn/internal/wire"
)

const (
	defaultConfigPath = "~/.acorn/acorn.yaml"
	// loginShellTimeout bounds the run of the owner's login shell that
	// gives Oak the environment Terminal has.
	loginShellTimeout = 15 * time.Second
	// continueSweepInterval is how often decided runs are resumed, and
	// runs started on owner messages left waiting with no run going.
	continueSweepInterval = time.Minute
)

// oak is the running app: its container once built, and the background
// work that uses it.
type oak struct {
	ctx    context.Context
	cancel context.CancelFunc
	// began is set as start begins, and started closed as it returns.
	began     atomic.Bool
	started   chan struct{}
	container *wire.Container
	workers   sync.WaitGroup
}

func main() {
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	app := &oak{ctx: ctx, cancel: cancel, started: make(chan struct{})}
	mygo.App.WhenReady(func() {
		app.began.Store(true)
		go app.start(os.Args[1:])
	})
	runErr := mygo.App.Run()
	app.cancel()
	if app.began.Load() {
		<-app.started
	}
	if err := errors.Join(runErr, app.stop()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// start brings Oak up and opens its window. When a step fails, Oak shows
// why in a dialog and exits; a quit while it starts only stops it.
func (o *oak) start(args []string) {
	defer close(o.started)
	err := o.open(args)
	if err == nil || o.ctx.Err() != nil {
		return
	}
	mygo.Dialog.Error("Oak 无法启动", errors.Join(err, o.stop()).Error())
	mygo.App.Exit(1)
}

// open takes the owner's login environment, reads the config, builds the
// container, continues the runs the last quit cut off, starts the
// background work and opens the window.
func (o *oak) open(args []string) error {
	flags := flag.NewFlagSet("oak", flag.ContinueOnError)
	configPath := flags.String("c", defaultConfigPath, "config file path")
	if err := flags.Parse(args); err != nil {
		return err
	}
	shellCtx, cancel := context.WithTimeout(o.ctx, loginShellTimeout)
	env, err := local.LoginShellEnv(shellCtx, os.Getenv("SHELL"))
	cancel()
	if err != nil {
		return err
	}
	for name, value := range env {
		if err := os.Setenv(name, value); err != nil {
			return fmt.Errorf("set %s from the login shell: %w", name, err)
		}
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if err := terminal.Load(); err != nil {
		return fmt.Errorf("load the terminal: %w", err)
	}
	var opts wire.Options
	if mygo.NotificationsSupported() {
		opts.Pusher = oakui.Notifier{}
	}
	container, err := wire.NewContainer(o.ctx, cfg, opts)
	if err != nil {
		return err
	}
	o.container = container
	services := container.Services()
	if err := services.Runs.ResumeCutRuns(o.ctx); err != nil {
		return fmt.Errorf("continue the runs cut off when Oak quit: %w", err)
	}
	o.workers.Go(func() { container.WakeScheduler().Run(o.ctx) })
	o.workers.Go(func() { container.MemoryWorker().Run(o.ctx) })
	o.workers.Go(func() { container.NewsWorker().Run(o.ctx) })
	o.workers.Go(func() { continueRuns(o.ctx, container.ContinueRuns) })
	mygo.NewWindow(mygo.WindowOptions{
		Title:     "Oak",
		Width:     1200,
		Height:    800,
		MinWidth:  720,
		MinHeight: 480,
		StateKey:  "main",
		Content:   ui.View(oakui.Main(services)),
	})
	return nil
}

// stop ends the background work, then closes the container, which records
// the end of the runs still going.
func (o *oak) stop() error {
	o.cancel()
	o.workers.Wait()
	if o.container == nil {
		return nil
	}
	container := o.container
	o.container = nil
	return container.Close()
}

// continueRuns resumes decided runs and starts runs on waiting owner
// messages now and then every continueSweepInterval, so a resume that was
// lost and messages left waiting still get their run.
func continueRuns(ctx context.Context, sweep func(context.Context) error) {
	ticker := time.NewTicker(continueSweepInterval)
	defer ticker.Stop()
	for {
		if err := sweep(ctx); err != nil {
			slog.Error("continue runs", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
