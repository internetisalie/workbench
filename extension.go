package workbench

import (
	"context"
	"fmt"
	"slices"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"
)

// Extension brings panels, commands, links and settings into a workbench.
type Extension struct {
	// Name is unique in a workbench.
	Name string
	// Side is where the error is shown if the extension fails before it has a panel.
	Side Side
	// Start registers everything the extension has. It must not wait for anything: slow
	// work goes into Load.Go.
	Start func(*Load) error
}

// Load is one loading of an extension. An extension belongs to the one service it was
// built with, so a service that is replaced comes with a new loading, and nothing that
// was asked for in an old one reaches the new one.
type Load struct {
	workbench *Workbench
	identity
	span
	registry
	hooks
	invalid error
}

type identity struct {
	name   string
	number int // tells this loading from every other
	side   Side
}

// span is how long a loading lasts.
type span struct {
	ctx     context.Context
	cancel  context.CancelFunc
	ended   bool
	failing bool // it is about to end
}

// registry holds what a loading has registered.
type registry struct {
	panels   []*Panel
	commands []Command
	settings []settingRow
	links    []Link
}

// hooks are what a loading wants to hear before it ends; see BeforeClose and OnEnd.
type hooks struct {
	beforeClose func() bool
	onEnd       []func() error
}

// Side is the rail that a panel's button is on.
type Side uint8

const (
	Left Side = iota
	Right
)

// PanelOptions describe a panel to Load.Panel.
type PanelOptions struct {
	// ID is unique in the extension.
	ID    string
	Title string
	Icon  *paint.Path
	Side  Side
	// Build draws the panel at a record, which is empty for the panel itself. It must not
	// do anything else, and it returns a widget. The panel scrolls, so what Build returns
	// takes the height it needs; content that is to take the panel's height, and scroll by
	// itself, is returned as a Fill.
	Build func(record string) gowaku.Widget
}

// Panel is a button on a rail and what it opens. Each side shows one panel at a time.
type Panel struct {
	options PanelOptions
	load    *Load
	count   int
	record  string
	scroll  basic.ScrollController
	// opening is the number of the latest opening. What was asked for in an earlier one
	// no longer changes the view.
	opening int
}

// Command is an action with a name, which the command palette (Ctrl+Shift+P) finds.
type Command struct {
	Name     string
	Shortcut interact.Shortcut // optional
	Run      func()
}

// Panel registers a panel.
func (l *Load) Panel(options PanelOptions) *Panel {
	if slices.ContainsFunc(l.panels, func(p *Panel) bool { return p.options.ID == options.ID }) {
		l.invalid = fmt.Errorf("two panels are called %q", options.ID)
	}
	p := &Panel{options: options, load: l}
	l.panels = append(l.panels, p)
	return p
}

// Command registers a command. A shortcut that is taken makes the loading fail.
func (l *Load) Command(command Command) {
	for _, other := range l.workbench.loads {
		for _, taken := range other.commands {
			if command.Shortcut != (interact.Shortcut{}) && taken.Shortcut == command.Shortcut {
				l.invalid = fmt.Errorf("%s of %q already belongs to %q", command.Shortcut, command.Name, taken.Name)
			}
		}
	}
	l.commands = append(l.commands, command)
}

// Go runs fn on a goroutine of its own. Its context ends when the extension is unloaded.
// Drain waits for fn, and once the workbench is closed, fn is not run.
func (l *Load) Go(fn func(context.Context)) {
	w := l.workbench
	w.start(func() {
		if err := contain(func() error { fn(l.ctx); return nil }); err != nil {
			w.post(func() { l.fail(err) })
		}
	})
}

// Update runs fn on the window's goroutine and draws the window again. Once the extension
// is unloaded, fn is dropped.
func (l *Load) Update(fn func()) { l.workbench.post(func() { l.call(fn) }) }

// call runs a callback of the extension, unless it is gone or about to go.
func (l *Load) call(fn func()) {
	if l.stopped() {
		return
	}
	if err := contain(func() error { fn(); return nil }); err != nil {
		l.fail(err)
	}
}

// SetCount sets the number on the panel's button. Zero shows none.
func (p *Panel) SetCount(n int) {
	p.count = n
	p.load.workbench.changed()
}

// Open shows the panel at a record. An empty record is the panel itself.
func (p *Panel) Open(record string) {
	w := p.load.workbench
	if !slices.Contains(w.loads, p.load) {
		return
	}
	if record != p.record {
		p.scroll.JumpTo(0) // the place in one record means nothing in another
	}
	p.record = record
	if !p.shown() {
		if previous := w.open[p.options.Side]; previous != nil {
			previous.Close()
		}
		w.opening++
		p.opening = w.opening
		w.open[p.options.Side] = p
	}
	w.changed()
}

// Close hides the panel. It opens again at the same record.
func (p *Panel) Close() {
	if p.shown() {
		p.load.workbench.open[p.options.Side] = nil
		p.load.workbench.changed()
	}
}

func (p *Panel) toggle() {
	if p.shown() {
		p.Close()
	} else {
		p.Open(p.record)
	}
}

func (p *Panel) shown() bool { return p.load.workbench.open[p.options.Side] == p }

// panelID names the request rows of a panel, which outlive its loading.
type panelID struct{ extension, panel string }

func (p *Panel) key() panelID { return panelID{extension: p.load.name, panel: p.options.ID} }
