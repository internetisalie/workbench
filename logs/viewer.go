package logs

import (
	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
)

// Log is a viewer of a live source. It keeps its filter while it is not shown.
type Log struct {
	load   *workbench.Load
	open   func(*Lines) (stop func())
	query  string
	clock  *paint.Path
	follow *paint.Path
}

// New returns a viewer for the extension that l is a loading of. Each time the view
// appears, open is called on the window's goroutine with new, empty Lines. It starts the
// source without waiting for it, and returns what ends it, or nil. The source calls Ready
// as soon as it is open. stop is called when the view goes away, but not once the
// extension is unloaded, so what open starts ends with the loading too. The source hands
// over what it reads as Lines says, one Update at a time.
func New(l *workbench.Load, open func(*Lines) (stop func())) *Log {
	return &Log{load: l, open: open, clock: glyph(clockPath), follow: glyph(followPath)}
}

// View is the viewer. It takes the height it is given, which must be bounded: a panel
// returns it in a workbench.Fill.
func (v *Log) View() gowaku.Widget { return gowaku.Keyed(v, view{log: v}) }

// opening is one appearance of the view.
type opening struct {
	lines  *Lines
	stop   func()
	closed bool
}

func (v *Log) appear(changed func()) *opening {
	o := &opening{lines: &Lines{changed: changed}}
	o.lines.kept.search(v.query)
	v.load.Update(func() {
		if !o.closed {
			o.stop = v.open(o.lines)
		}
	})
	return o
}

func (v *Log) disappear(o *opening) {
	o.closed, o.lines.changed = true, nil
	if o.stop != nil {
		v.load.Update(o.stop)
	}
}

type view struct {
	gowaku.StatefulBase
	log *Log
}

type viewState struct {
	gowaku.StateOf[view]
	opening  *opening
	hideTime bool
	away     bool       // the rows are not at their end
	rows     *rowsState // the latest rows shown
}

func (view) CreateState() gowaku.State { return &viewState{} }

func (s *viewState) InitState() {
	s.opening = s.Widget().log.appear(func() { s.SetState(func() {}) })
}

func (s *viewState) Dispose() { s.Widget().log.disappear(s.opening) }

func (s *viewState) Build(ctx gowaku.BuildContext) gowaku.Widget {
	shown := s.opening.lines.kept.matching()
	return basic.Column{Cross: layout.CrossStretch, Spacing: theme.Space6, Children: []gowaku.Widget{
		toolbar{view: s, shown: len(shown)},
		basic.Expanded{Child: s.body(ctx, shown)},
	}}
}

// body is the rows, or why there are none, below why the source cannot be read.
func (s *viewState) body(ctx gowaku.BuildContext, shown []*line) gowaku.Widget {
	lines := s.opening.lines
	var content gowaku.Widget = basic.SizedBox{}
	switch {
	case !lines.ready:
		content = note(ctx, "Loading…")
	case len(shown) > 0:
		// Another filter opens at the end.
		content = gowaku.Keyed(s.Widget().log.query, rows{lines: shown, view: s})
	case len(lines.kept.lines) > 0:
		content = note(ctx, "No matches")
	case !lines.failed:
		content = note(ctx, "No logs")
	}
	var above gowaku.Widget = basic.SizedBox{}
	if lines.failed {
		above = failure(ctx, lines.reason)
	}
	return basic.Column{Cross: layout.CrossStretch, Children: []gowaku.Widget{above, basic.Expanded{Child: content}}}
}

func (s *viewState) search(query string) {
	s.SetState(func() {
		s.Widget().log.query = query
		s.opening.lines.kept.search(query)
	})
}

func note(ctx gowaku.BuildContext, text string) gowaku.Widget {
	th := basic.ThemeOf(ctx)
	return basic.Text{Content: text, Style: th.Text.Body.WithColor(th.Color.Ink2)}
}

func failure(ctx gowaku.BuildContext, reason string) gowaku.Widget {
	th := basic.ThemeOf(ctx)
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space6, Children: []gowaku.Widget{
		basic.Text{Content: "Could not read logs", Style: th.Text.Headline.WithColor(th.Color.Danger)},
		basic.Text{Content: reason},
		basic.SizedBox{},
	}}
}
