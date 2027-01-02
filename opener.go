package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

type State string

const (
	Stopped  State = "stopped"
	Starting State = "starting"
	Running  State = "running"
	Closing  State = "closing"
)

// Status is what a phone sees of an app. Error says why the last opening or closing failed.
type Status struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	State    State  `json:"state"`
	CanClose bool   `json:"canClose"`
	Error    string `json:"error,omitempty"`
}

// failure holds only while the app stays in the state the failed action left it in.
type failure struct {
	state   State
	message string
}

const (
	quickTimeout = 10 * time.Second
	stackTimeout = 15 * time.Minute
	readyTimeout = 2 * time.Minute
	quitTimeout  = 20 * time.Second
	outputLimit  = 64 * 1024
)

// quitScript asks an app to quit as its own menu does, so it can still save or ask.
// Unlike "tell application to quit", it needs no Automation permission.
const quitScript = `function run(args) {
	ObjC.import("AppKit");
	$.NSRunningApplication.runningApplicationsWithBundleIdentifier(args[0]).js.forEach((app) => app.terminate);
}`

// runner runs one program and returns its combined output.
type runner func(ctx context.Context, dir, name string, args ...string) (string, error)

type Opener struct {
	apps   []App
	run    runner
	client *http.Client
	poll   time.Duration
	quit   time.Duration

	mu       sync.Mutex
	busy     map[string]State
	failures map[string]failure
	jobs     sync.WaitGroup
	ctx      context.Context
}

func newOpener(ctx context.Context, apps []App, run runner) *Opener {
	return &Opener{
		apps: apps,
		run:  run,
		client: &http.Client{
			Timeout:       2 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		poll:     time.Second,
		quit:     quitTimeout,
		busy:     map[string]State{},
		failures: map[string]failure{},
		ctx:      ctx,
	}
}

func (o *Opener) find(id string) (App, bool) {
	for _, app := range o.apps {
		if app.ID == id {
			return app, true
		}
	}
	return App{}, false
}

func (o *Opener) list(ctx context.Context) []Status {
	statuses := make([]Status, len(o.apps))
	var wait sync.WaitGroup
	for index, app := range o.apps {
		wait.Go(func() { statuses[index] = o.status(ctx, app) })
	}
	wait.Wait()
	return statuses
}

func (o *Opener) status(ctx context.Context, app App) Status {
	running := o.running(ctx, app)
	o.mu.Lock()
	defer o.mu.Unlock()
	status := Status{ID: app.ID, Name: app.Name, State: Stopped, CanClose: app.canClose()}
	if running {
		status.State = Running
	}
	if busy, ok := o.busy[app.ID]; ok {
		status.State = busy
	} else if failed := o.failures[app.ID]; failed.state == status.State {
		status.Error = failed.message
	}
	return status
}

func (o *Opener) running(ctx context.Context, app App) bool {
	running, err := o.check(ctx, app)
	if err != nil {
		slog.Warn("could not check an app", "app", app.ID, "error", err)
	}
	return running
}

func (o *Opener) check(ctx context.Context, app App) (bool, error) {
	if app.Stack != nil {
		return o.answers(ctx, *app.Stack), nil
	}
	ctx, cancel := context.WithTimeout(ctx, quickTimeout)
	defer cancel()
	output, err := o.run(ctx, "", "/usr/bin/lsappinfo", "find", "bundleid="+app.BundleID)
	return err == nil && strings.Contains(output, "ASN:"), err
}

// answers checks that the stack itself is behind its port, not another app.
func (o *Opener) answers(ctx context.Context, stack Stack) bool {
	url := fmt.Sprintf("http://127.0.0.1:%d/api/v1/identity", stack.resolve(stack.IdentityPort))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	response, err := o.client.Do(request)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var identity struct {
		App string `json:"app"`
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&identity)
	return err == nil && response.StatusCode == http.StatusOK && identity.App == stack.IdentityApp
}

// open starts opening an app and returns at once; status tells how it went.
func (o *Opener) open(app App) { o.start(app, Starting, Stopped, o.launch) }

// close starts closing an app and returns at once; status tells how it went.
func (o *Opener) close(app App) { o.start(app, Closing, Running, o.shut) }

// start changes nothing while the app is still starting or closing.
func (o *Opener) start(app App, during, ifFailed State, action func(App) error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.busy[app.ID]; ok {
		return
	}
	o.busy[app.ID] = during
	delete(o.failures, app.ID)
	o.jobs.Go(func() {
		err := action(app)
		o.mu.Lock()
		defer o.mu.Unlock()
		delete(o.busy, app.ID)
		if err != nil {
			o.failures[app.ID] = failure{ifFailed, err.Error()}
			slog.Error("failed", "action", during, "app", app.ID, "error", err)
			return
		}
		slog.Info("done", "action", during, "app", app.ID)
	})
}

func (o *Opener) launch(app App) error {
	if app.Stack == nil {
		return o.launchBundle(app)
	}
	stack := *app.Stack
	if !o.answers(o.ctx, stack) {
		if err := o.startStack(app); err != nil {
			return err
		}
	}
	return o.runOpen(fmt.Sprintf("http://localhost:%d", stack.resolve(stack.PagePort)))
}

func (o *Opener) launchBundle(app App) error {
	if err := o.runOpen("-b", app.BundleID); err != nil {
		if strings.Contains(err.Error(), "LSCopyApplicationURLsForBundleIdentifier") {
			return fmt.Errorf("%s is not installed on this Mac", app.Name)
		}
		return err
	}
	return o.waitUntil(readyTimeout, func() bool { return o.running(o.ctx, app) },
		app.Name+" did not start")
}

func (o *Opener) startStack(app App) error {
	stack := *app.Stack
	if err := o.runStack(app, stack.Command, stackTimeout, "start"); err != nil {
		return err
	}
	return o.waitUntil(readyTimeout, func() bool { return o.answers(o.ctx, stack) },
		app.Name+" was started, but does not answer")
}

func (o *Opener) runStack(app App, command []string, limit time.Duration, verb string) error {
	dir := app.Stack.Dir
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is not on this Mac: %s is missing", app.Name, dir)
	}
	ctx, cancel := context.WithTimeout(o.ctx, limit)
	defer cancel()
	output, err := o.run(ctx, dir, command[0], command[1:]...)
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%s did not %s within %s", app.Name, verb, limit)
	}
	slog.Error("a stack's command failed", "app", app.ID, "action", verb, "output", output)
	return fmt.Errorf("%s did not %s: %s", app.Name, verb, lastLine(output, err))
}

func (o *Opener) shut(app App) error {
	message := app.Name + " is still open. It may be waiting for an answer on the Mac."
	if app.Stack != nil {
		if err := o.runStack(app, app.Stack.StopCommand, readyTimeout, "stop"); err != nil {
			return err
		}
		message = app.Name + " was stopped, but still answers"
	} else {
		ctx, cancel := context.WithTimeout(o.ctx, quickTimeout)
		defer cancel()
		output, err := o.run(ctx, "", "/usr/bin/osascript", "-l", "JavaScript", "-e", quitScript, app.BundleID)
		if err != nil {
			return fmt.Errorf("macOS could not close it: %s", lastLine(output, err))
		}
	}
	return o.waitUntil(o.quit, func() bool {
		running, err := o.check(o.ctx, app)
		return err == nil && !running
	}, message)
}

func (o *Opener) runOpen(args ...string) error {
	ctx, cancel := context.WithTimeout(o.ctx, quickTimeout)
	defer cancel()
	if output, err := o.run(ctx, "", "/usr/bin/open", args...); err != nil {
		return fmt.Errorf("macOS could not open it: %s", lastLine(output, err))
	}
	return nil
}

func (o *Opener) waitUntil(limit time.Duration, done func() bool, message string) error {
	deadline := time.Now().Add(limit)
	for !done() {
		if time.Now().After(deadline) {
			return errors.New(message)
		}
		select {
		case <-o.ctx.Done():
			return o.ctx.Err()
		case <-time.After(o.poll):
		}
	}
	return nil
}

func lastLine(output string, err error) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	last := strings.TrimSpace(lines[len(lines)-1])
	if last == "" {
		return err.Error()
	}
	if runes := []rune(last); len(runes) > 300 {
		return string(runes[:300])
	}
	return last
}

// tail keeps the end of a program's output, where the error is.
type tail struct{ data []byte }

func (t *tail) Write(chunk []byte) (int, error) {
	t.data = append(t.data, chunk...)
	if extra := len(t.data) - outputLimit; extra > 0 {
		t.data = append(t.data[:0], t.data[extra:]...)
	}
	return len(chunk), nil
}

func runProgram(ctx context.Context, dir, name string, args ...string) (string, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = dir
	command.WaitDelay = 5 * time.Second
	var output tail
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	return string(output.data), err
}
