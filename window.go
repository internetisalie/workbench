package workbench

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
	"github.com/bankai-tensei/gowaku/widgets/interact"
	"github.com/bankai-tensei/gowaku/widgets/overlay"
)

const (
	railWidth  = 48
	panelWidth = 340
)

// MinSize is the smallest window, for gowaku.App.MinSize: both rails, a panel on each side
// and something of what is between them.
var MinSize = geom.Size{W: 2*(railWidth+panelWidth) + 200, H: 480}

// Window returns the content of the window, for gowaku.App.Home. Use it once at a time.
func (w *Workbench) Window() gowaku.Widget { return window{workbench: w} }

type window struct {
	gowaku.StatefulBase
	workbench *Workbench
}

type windowState struct{ gowaku.StateOf[window] }

func (window) CreateState() gowaku.State { return &windowState{} }

func (s *windowState) InitState() {
	w, post := s.Widget().workbench, s.Poster()
	w.view = s
	w.setWake(func() { post(w.runQueued) })
}

func (s *windowState) Dispose() {
	w := s.Widget().workbench
	w.view = nil
	w.setWake(nil)
}

func (s *windowState) Build(gowaku.BuildContext) gowaku.Widget {
	w := s.Widget().workbench
	var actions []interact.Action
	for _, l := range w.loads {
		for _, c := range l.commands {
			actions = append(actions, interact.Action{
				Label:    strings.ReplaceAll(c.Name, "&", "&&"),
				Shortcut: c.Shortcut,
				OnInvoke: func() { l.call(c.Run) },
			})
		}
	}
	return field.CommandPalette{Actions: actions, Child: interact.Actions{Actions: actions, Child: basic.Row{
		Cross: layout.CrossStretch,
		Children: []gowaku.Widget{
			rail{workbench: w, side: Left}, w.panel(Left),
			basic.Expanded{Child: w.home},
			w.panel(Right), rail{workbench: w, side: Right},
		},
	}}}
}

type rail struct {
	gowaku.StatelessBase
	workbench *Workbench
	side      Side
}

func (r rail) Build(ctx gowaku.BuildContext) gowaku.Widget {
	var buttons []gowaku.Widget
	for _, l := range r.workbench.loads {
		for _, p := range l.panels {
			if p.options.Side == r.side {
				buttons = append(buttons, gowaku.Keyed(p, railButton{panel: p}))
			}
		}
	}
	return basic.Container{
		Width: railWidth, Color: basic.ThemeOf(ctx).Color.Sidebar, Padding: geom.Symmetric(theme.Space6, theme.Space8),
		Child: basic.Column{Spacing: theme.Space8, Children: buttons},
	}
}

type railButton struct {
	gowaku.StatelessBase
	panel *Panel
}

func (b railButton) Build(ctx gowaku.BuildContext) gowaku.Widget {
	th, p := basic.ThemeOf(ctx), b.panel
	press := interact.Pressable{Label: p.options.Title, OnPress: p.toggle, Build: func(s interact.PressState) core.Widget {
		var ground geom.Color
		switch {
		case p.shown():
			ground = th.Color.AccentTint
		case s.Hovered:
			ground = th.Color.Fill
		}
		return interact.FocusRing{Visible: s.FocusVisible, Radius: th.Radius.Control, Child: basic.Container{
			Color: ground, Radius: th.Radius.Control,
			// The count stays inside the button, since the edge of the window may be beside it.
			Child: basic.Stack{Children: []gowaku.Widget{
				basic.Pad(theme.Space6, basic.Icon{Path: p.options.Icon, Color: th.Color.Ink2}),
				basic.Positioned{AnchorRight: true, Child: control.Badge{Count: p.count}},
			}},
		}}
	}}
	if p.count > 0 {
		press.Value = strconv.Itoa(p.count)
	}
	if p.shown() {
		press.State = semantics.Selected
	}
	return overlay.Tooltip{Message: p.options.Title, Beside: true, Child: press}
}

// Fill is a panel's content that takes the panel's height instead of scrolling with it,
// such as a list that scrolls by itself. A panel's Build returns the Fill itself, not
// inside another widget.
type Fill struct {
	gowaku.StatelessBase
	Child gowaku.Widget
}

// Build implements gowaku.StatelessWidget.
func (f Fill) Build(gowaku.BuildContext) gowaku.Widget { return f.Child }

// panelKey tells one opening of a panel from the next, and a failed one from a working one.
type panelKey struct {
	panel   *Panel
	opening int
	ended   bool
}

func (w *Workbench) panel(side Side) gowaku.Widget {
	p := w.open[side]
	if p == nil {
		return basic.SizedBox{}
	}
	return gowaku.Keyed(panelKey{p, p.opening, p.load.ended}, panelFrame{panel: p})
}

type panelFrame struct {
	gowaku.StatefulBase
	panel *Panel
}

type panelFrameState struct {
	gowaku.StateOf[panelFrame]
	previous core.FocusTarget // had the keyboard before the panel opened
}

func (panelFrame) CreateState() gowaku.State { return &panelFrameState{} }

// close gives the keyboard back to where it was.
func (s *panelFrameState) close() {
	if s.previous != nil {
		core.RestoreFocus(s.previous)
	}
	s.Widget().panel.Close()
}

func (s *panelFrameState) Build(ctx gowaku.BuildContext) gowaku.Widget {
	th, p := basic.ThemeOf(ctx), s.Widget().panel
	w := p.load.workbench
	children := []gowaku.Widget{
		basic.Row{Cross: layout.CrossCenter, Children: []gowaku.Widget{
			basic.Expanded{Child: interact.Semantics{Role: semantics.RoleHeading, Level: 1, Label: p.options.Title,
				Child: basic.Text{Content: p.options.Title, Style: th.Text.Title.WithMaxLines(1)}}},
			control.Button{Label: "Close " + p.options.Title, Icon: icons.Close(), HideLabel: true, Style: control.ButtonQuiet, OnPress: s.close},
		}},
		basic.Expanded{Child: core.ErrorBoundary{Child: panelBody{panel: p, record: p.record}, OnPanic: p.load.drawFailed}},
	}
	if requests := w.requests[p.key()]; len(requests) > 0 {
		var views []gowaku.Widget
		for _, q := range requests {
			views = append(views, gowaku.Keyed(q, requestView{request: q}))
		}
		// However many there are, most of the panel stays the extension's. The newest is
		// at the end, where the view opens.
		children = append(children, interact.Semantics{Role: semantics.RoleGroup, Label: "Requests", Child: basic.ConstrainedBox{
			MaxHeight: basic.WindowSizeOf(ctx).H / 3, Child: basic.Scroll{Fit: true, StickToEnd: true, Child: column(views...)},
		}})
	}
	return interact.Actions{
		Actions: []interact.Action{{Label: "Close panel", Shortcut: interact.Shortcut{Key: input.KeyEscape}, OnInvoke: s.close}},
		Child: interact.Focus{Enabled: true, Autofocus: true, OnAutofocus: func(t core.FocusTarget) { s.previous = t },
			Child: basic.Container{
				Width: panelWidth, Color: th.Color.Card, Padding: geom.All(theme.Space12),
				Child: basic.Column{Cross: layout.CrossStretch, Spacing: theme.Space12, Children: children},
			}},
	}
}

// drawFailed takes the loading down, like any other failure of its code.
func (l *Load) drawFailed(cause core.Panic) {
	slog.Error("An extension panicked", "panic", cause.Value, "stack", string(cause.Stack))
	l.abandon(errors.New(cause.String()))
}

// panelBody calls the extension below the error boundary.
type panelBody struct {
	gowaku.StatelessBase
	panel  *Panel
	record string
}

// A loading that has failed in this frame is not called; one that has ended shows why.
func (b panelBody) Build(gowaku.BuildContext) gowaku.Widget {
	p := b.panel
	if l := p.load; l.failing && !l.ended {
		return basic.SizedBox{}
	}
	switch built := p.options.Build(b.record).(type) {
	case nil:
		panic(errors.New("a panel's Build returned no widget"))
	case Fill:
		return built
	default:
		return basic.Scroll{Controller: &p.scroll, Child: built}
	}
}

type failure struct {
	gowaku.StatelessBase
	name, reason string
}

func (f failure) Build(ctx gowaku.BuildContext) gowaku.Widget {
	th := basic.ThemeOf(ctx)
	return column(
		basic.Text{Content: f.name + " has failed.", Style: th.Text.Headline.WithColor(th.Color.Danger)},
		basic.Text{Content: f.reason},
	)
}

// requestView shows how a request stands.
type requestView struct {
	gowaku.StatelessBase
	request *request
}

func (v requestView) Build(ctx gowaku.BuildContext) gowaku.Widget {
	th, q := basic.ThemeOf(ctx), v.request
	w := q.panel.load.workbench
	children := []gowaku.Widget{
		basic.Text{Content: q.Title, Style: th.Text.Headline},
	}
	if q.Outcome == Unknown {
		children = append(children, basic.Text{Content: "It is not known whether this was done."}, Details{Text: q.Reason})
	} else {
		children = append(children, basic.Text{Content: strings.TrimSuffix(string(q.Outcome)+": "+q.Reason, ": ")})
	}
	var buttons []gowaku.Widget
	if q.canRepeat() {
		buttons = append(buttons, control.Button{Label: "Ask again", Hint: q.Title, Size: control.ButtonSmall, OnPress: func() { w.repeat(q) }})
	}
	if q.Outcome != Waiting {
		buttons = append(buttons, control.Button{Label: "Dismiss", Hint: q.Title, Size: control.ButtonSmall, Style: control.ButtonQuiet,
			OnPress: func() { w.dismiss(q) }})
	}
	if len(buttons) > 0 {
		children = append(children, basic.HStack(buttons...))
	}
	return basic.Container{Color: th.Color.Fill, Radius: th.Radius.Control, Padding: geom.All(theme.Space10),
		Child: basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space6, Children: children}}
}
