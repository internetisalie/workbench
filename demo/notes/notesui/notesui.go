// Package notesui is the demo's Go extension: a panel for one instance of the notes. It is
// the same code whatever supplies the instance.
package notesui

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/layout"
	"github.com/bankai-tensei/gowaku/paint"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/theme"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
	"github.com/bankai-tensei/gowaku/widgets/interact"
)

// Panel is the ID of the panel. Its records are the IDs of notes.
const Panel = "notes"

// Options say which instance the extension shows, and how.
type Options struct {
	// Instance names the extension and its panel.
	Instance string
	Icon     *paint.Path
	Notes    notes.Notes
	// Trouble says what is wrong with the instance. Any goroutine may call it.
	Trouble  func() Trouble
	Side     workbench.Side
	Shortcut interact.Shortcut
	// Every is how often Trouble is asked, and an unreachable service is tried again.
	Every time.Duration
}

// Trouble is empty while an instance is ready.
type Trouble struct {
	State string // one word, such as unreachable
	// Details is the technical reason. The panel shows it on request.
	Details string
}

type extension struct {
	Options
	load        *workbench.Load
	panel       *workbench.Panel
	newestFirst *workbench.Setting[bool]

	// for the window's goroutine
	now     notes.Following
	trouble Trouble
}

// New returns the extension for one instance.
func New(options Options) workbench.Extension {
	return workbench.Extension{Name: options.Instance, Start: func(l *workbench.Load) error {
		x := &extension{Options: options, load: l}
		x.newestFirst = workbench.Declare(l, "Newest note first", false)
		x.panel = l.Panel(workbench.PanelOptions{
			ID: Panel, Title: x.Instance, Icon: x.Icon, Side: x.Side,
			Build: func(record string) gowaku.Widget { return view{x: x, record: record} },
		})
		l.Command(workbench.Command{Name: "Show " + x.Instance, Shortcut: x.Shortcut, Run: func() { x.panel.Open("") }})
		l.Go(func(ctx context.Context) {
			notes.Follow(ctx, x.Notes, x.Every, func(now notes.Following) {
				l.Update(func() {
					x.now = now
					x.panel.SetCount(len(now.List.Notes))
				})
			})
		})
		l.Go(func(ctx context.Context) { x.watch(ctx, l) })
		return nil
	}}
}

func (x *extension) watch(ctx context.Context, l *workbench.Load) {
	var last Trouble
	for ctx.Err() == nil {
		if trouble := x.Trouble(); trouble != last {
			last = trouble
			l.Update(func() { x.trouble = trouble })
		}
		select {
		case <-time.After(x.Every):
		case <-ctx.Done():
		}
	}
}

// write asks for a new note, or for a new text of the note id.
func (x *extension) write(id, text string, then func(workbench.Result)) workbench.Request {
	r := workbench.Request{Title: fmt.Sprintf("Add “%s”", text), Record: id, Then: then}
	if id != "" {
		r.Title = fmt.Sprintf("Change %s to “%s”", id, text)
	}
	if text != "" {
		r.Do = func(ctx context.Context, number string) workbench.Result {
			result := x.Notes.Write(ctx, notes.Request{Number: number, ID: id, Text: text})
			return workbench.Result{Outcome: workbench.Outcome(result.Outcome), Reason: result.Reason}
		}
	}
	return r
}

// view is the panel. What is being typed lives here, and goes when the panel closes.
type view struct {
	gowaku.StatefulBase
	x      *extension
	record string
}

type viewState struct {
	gowaku.StateOf[view]
	draft string // of a new note
	edit  *edit  // of the record, or nil if its text was not touched
}

// edit is a new text of a note. Once it is saved, it stays only until the list has moved on
// from the text it replaced: from then on the field follows the list again.
type edit struct {
	text, replaced string
	saved          bool
}

func (view) CreateState() gowaku.State { return &viewState{} }

func (s *viewState) DidUpdateWidget(old gowaku.Widget) {
	if old.(view).record != s.Widget().record {
		s.edit = nil
	}
	if s.edit != nil && s.edit.saved {
		if note, ok := s.note(); ok && note.Text != s.edit.replaced {
			s.edit = nil
		}
	}
}

// note returns the record as the list has it.
func (s *viewState) note() (notes.Note, bool) {
	all, id := s.Widget().x.now.List.Notes, s.Widget().record
	if i := slices.IndexFunc(all, func(n notes.Note) bool { return n.ID == id }); i >= 0 {
		return all[i], true
	}
	return notes.Note{}, false
}

func (s *viewState) Build(ctx gowaku.BuildContext) gowaku.Widget {
	x := s.Widget().x
	children := []gowaku.Widget{}
	if x.trouble.State != "" {
		children = append(children, x.troubleNotice(ctx))
	}
	if x.now.Known && x.now.Err != nil {
		children = append(children, notice(ctx, "This list may be old."))
	}
	// A long list scrolls by itself, so that what is below it stays near.
	children = append(children, basic.ConstrainedBox{MinHeight: 120, MaxHeight: max(120, basic.WindowSizeOf(ctx).H/3), Child: s.list(ctx)})
	if s.Widget().record != "" {
		children = append(children, gowaku.Keyed(s.Widget().record, s.editor(ctx)))
	}
	children = append(children,
		field.Input{Label: "New note", Value: s.draft, OnChange: func(v string) { s.SetState(func() { s.draft = v }) }},
		basic.HStack(x.panel.Button("Add note", control.ButtonPrimary, x.write("", s.draft, s.added(s.draft)))),
	)
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space12, Children: children}
}

// added clears the field once the note is stored, unless something else was typed since. It
// does so too if that is not known: the request keeps the text and can be asked again, and
// another one could store the note twice.
func (s *viewState) added(text string) func(workbench.Result) {
	return func(result workbench.Result) {
		if result.Outcome != workbench.Refused && s.draft == text {
			s.SetState(func() { s.draft = "" })
		}
	}
}

// saved lets the field follow the list again, unless something else was typed since.
func (s *viewState) saved(text, replaced string) func(workbench.Result) {
	return func(result workbench.Result) {
		if result.Outcome == workbench.Accepted && s.edit != nil && s.edit.text == text {
			s.SetState(func() { s.edit = &edit{text: text, replaced: replaced, saved: true} })
		}
	}
}

func (s *viewState) list(ctx gowaku.BuildContext) gowaku.Widget {
	x, record := s.Widget().x, s.Widget().record
	all := slices.Clone(x.now.List.Notes)
	switch {
	case !x.now.Known:
		return basic.Text{Content: "The notes have not been read yet."}
	case len(all) == 0:
		return basic.Text{Content: "There are no notes."}
	case x.newestFirst.Value():
		slices.Reverse(all)
	}
	th := basic.ThemeOf(ctx)
	var rows []gowaku.Widget
	for _, note := range all {
		row := interact.Pressable{Label: note.ID + " " + note.Text, Role: semantics.RoleListItem, OnPress: func() { x.panel.Open(note.ID) }}
		row.Build = func(p interact.PressState) gowaku.Widget {
			var ground geom.Color
			switch {
			case note.ID == record:
				ground = th.Color.AccentTint
			case p.Hovered:
				ground = th.Color.Fill
			}
			return interact.FocusRing{Visible: p.FocusVisible, Radius: th.Radius.Control, Child: basic.Container{
				Color: ground, Radius: th.Radius.Control, Padding: geom.All(theme.Space8),
				Child: basic.Row{Spacing: theme.Space8, Children: []gowaku.Widget{
					basic.Text{Content: note.ID, Style: th.Text.Headline},
					basic.Expanded{Child: basic.Text{Content: note.Text}},
				}},
			}}
		}
		if note.ID == record {
			row.State = semantics.Selected
		}
		rows = append(rows, gowaku.Keyed(note.ID, row))
	}
	return basic.Scroll{Fit: true, Child: basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Children: rows}}
}

// editor changes the text of the record that is shown.
func (s *viewState) editor(ctx gowaku.BuildContext) gowaku.Widget {
	x, id := s.Widget().x, s.Widget().record
	note, ok := s.note()
	if !ok {
		return basic.Text{Content: id + " is not in this list."}
	}
	text := note.Text
	if s.edit != nil {
		text = s.edit.text
	}
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space8, Children: []gowaku.Widget{
		// A long text scrolls by itself, so that the field and its button stay in reach.
		basic.ConstrainedBox{MaxHeight: max(120, basic.WindowSizeOf(ctx).H/4), Child: basic.Scroll{Fit: true, Child: x.load.Prose(x.Instance, note.Text)}},
		field.Input{Label: "Text of " + id, Value: text, OnChange: func(v string) { s.SetState(func() { s.edit = &edit{text: v} }) }},
		basic.HStack(x.panel.Button("Save", control.ButtonNormal, x.write(id, text, s.saved(text, note.Text)))),
	}}
}

func (x *extension) troubleNotice(ctx gowaku.BuildContext) gowaku.Widget {
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space4, Children: []gowaku.Widget{
		notice(ctx, x.Instance+" is "+x.trouble.State),
		workbench.Details{Text: x.trouble.Details},
	}}
}

func notice(ctx gowaku.BuildContext, message string) gowaku.Widget {
	th := basic.ThemeOf(ctx)
	return interact.Semantics{Label: message, Role: semantics.RoleText, Live: semantics.LivePolite, Child: basic.Row{Spacing: theme.Space8, Children: []gowaku.Widget{
		basic.Icon{Path: warning, Size: 18, Color: th.Color.Warning},
		basic.Expanded{Child: basic.Text{Content: message}},
	}}}
}

var warning = icons.Warning()
