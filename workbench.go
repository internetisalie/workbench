// Package workbench is a window that extensions fill. It owns the two rails, the panels
// beside them, the commands, the links, the settings and the requests, and knows nothing
// about what an extension is for.
//
// Everything here belongs to the goroutine that builds the window, except Load.Update and
// Load.Go, which any goroutine may call. An extension's code that fails, by an error or a
// panic, takes only that extension down: its panels then say what failed.
package workbench

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/icons"
)

// Workbench holds the loaded extensions and what the window shows of them.
type Workbench struct {
	ctx  context.Context
	home gowaku.Widget
	view *windowState // nil while there is no window

	loads   []*Load
	open    [2]*Panel // by Side
	opening int       // numbers each opening of a panel
	loading int       // numbers each loading of an extension
	secret  string    // in the addresses of links
	// These outlive panels and loads. They are kept by extension and panel or setting.
	requests map[string][]*request
	values   map[string]any

	mu     sync.Mutex // guards the fields below
	queued []func()
	wake   func()
}

// New returns a workbench with home in the middle of its window. Requests run under ctx.
func New(ctx context.Context, home gowaku.Widget) *Workbench {
	w := &Workbench{ctx: ctx, home: home, secret: rand.Text(), requests: map[string][]*request{}, values: map[string]any{}}
	_ = w.Load(settingsExtension(w)) // a failure shows in its panel, like any other
	return w
}

// Load starts an extension. If that fails, the extension stays loaded with nothing but a
// panel that shows the error, which Load also returns.
func (w *Workbench) Load(ext Extension) error {
	if w.find(ext.Name) != nil {
		return fmt.Errorf("extension %q is already loaded", ext.Name)
	}
	w.loading++
	l := &Load{workbench: w, name: ext.Name, number: w.loading, side: ext.Side}
	l.ctx, l.cancel = context.WithCancel(w.ctx)
	w.loads = append(w.loads, l)
	err := contain(func() error { return ext.Start(l) })
	if err == nil {
		err = l.invalid
	}
	if err != nil {
		l.fail(err)
		return fmt.Errorf("extension %q: %w", ext.Name, err)
	}
	w.changed()
	return nil
}

// Unload takes away everything the extension registered. Outcomes of its requests and
// values of its settings are kept for the next time it is loaded.
func (w *Workbench) Unload(name string) {
	l := w.find(name)
	if l == nil {
		return
	}
	l.end()
	for _, p := range l.panels {
		p.Close()
	}
	w.loads = slices.DeleteFunc(w.loads, func(other *Load) bool { return other == l })
	w.changed()
}

// Close unloads every extension.
func (w *Workbench) Close() {
	for len(w.loads) > 0 {
		w.Unload(w.loads[len(w.loads)-1].name)
	}
}

// Open opens a panel of an extension at a record. An empty record is the panel itself.
func (w *Workbench) Open(extension, panel, record string) error {
	if l := w.find(extension); l != nil {
		for _, p := range l.panels {
			if p.options.ID == panel {
				p.Open(record)
				return nil
			}
		}
	}
	return fmt.Errorf("there is no panel %q of %q", panel, extension)
}

func (w *Workbench) find(name string) *Load {
	for _, l := range w.loads {
		if l.name == name {
			return l
		}
	}
	return nil
}

func (w *Workbench) changed() {
	if w.view != nil {
		w.view.SetState(func() {})
	}
}

// post runs fn on the window's goroutine, or once there is a window.
func (w *Workbench) post(fn func()) {
	w.mu.Lock()
	w.queued = append(w.queued, fn)
	wake := w.wake
	w.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (w *Workbench) setWake(wake func()) {
	w.mu.Lock()
	w.wake = wake
	w.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (w *Workbench) runQueued() {
	w.mu.Lock()
	queued := w.queued
	w.queued = nil
	w.mu.Unlock()
	for _, fn := range queued {
		fn()
	}
	w.changed()
}

// contain runs code of an extension and turns a panic into an error.
func contain(fn func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			slog.Error("An extension panicked", "panic", v, "stack", string(debug.Stack()))
			err = fmt.Errorf("panic: %v", v)
		}
	}()
	return fn()
}

// fail takes the extension down and leaves its panels to say why.
func (l *Load) fail(err error) {
	if l.ended {
		return
	}
	slog.Error("An extension failed", "extension", l.name, "error", err)
	l.end()
	l.commands, l.settings, l.links = nil, nil, nil
	if len(l.panels) == 0 {
		l.panels = []*Panel{{options: PanelOptions{ID: "failed", Title: l.name, Side: l.side}, load: l}}
	}
	for _, p := range l.panels {
		p.options.Icon, p.count = icons.Warning(), 0
		p.options.Build = func(string) gowaku.Widget { return failure{name: l.name, reason: err.Error()} }
	}
	l.workbench.changed()
}

func (l *Load) end() {
	l.ended = true
	l.cancel()
}
