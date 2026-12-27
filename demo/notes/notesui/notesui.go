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
	panel       *workbench.Panel
	newestFirst *workbench.Setting[bool]

	// for the window's goroutine
	now     notes.Following
	trouble Trouble
}

// New returns the extension for one instance.
func New(options Options) workbench.Extension {
	return workbench.Extension{Name: options.Instance, Start: func(l *workbench.Load) error {
		x := &extension{Options: options}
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
	details bool    // whether those of the trouble are shown
	draft   string  // of a new note
	edit    *string // the new text of the record, or nil if it was not touched
}

func (view) CreateState() gowaku.State { return &viewState{} }

func (s *viewState) DidUpdateWidget(old gowaku.Widget) {
	if old.(view).record != s.Widget().record {
		s.edit = nil
	}
}

func (s *viewState) Build(ctx gowaku.BuildContext) gowaku.Widget {
	x := s.Widget().x
	children := []gowaku.Widget{}
	if x.trouble.State != "" {
		children = append(children, s.troubleNotice(ctx))
	}
	if x.now.Known && x.now.Err != nil {
		children = append(children, notice(ctx, "This list may be old."))
	}
	children = append(children, basic.Expanded{Child: s.list(ctx)})
	if s.Widget().record != "" {
		children = append(children, s.editor())
	}
	children = append(children,
		field.Input{Label: "New note", Value: s.draft, OnChange: func(v string) { s.SetState(func() { s.draft = v }) }},
		basic.HStack(x.panel.Button("Add note", control.ButtonPrimary, x.write("", s.draft, s.added(s.draft)))),
	)
	return basic.Column{Cross: layout.CrossStretch, Spacing: theme.Space12, Children: children}
}

// added clears the field once the note is stored, unless something else was typed since.
func (s *viewState) added(text string) func(workbench.Result) {
	return func(result workbench.Result) {
		if result.Outcome == workbench.Accepted && s.draft == text {
			s.SetState(func() { s.draft = "" })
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
	return basic.Scroll{Child: basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Children: rows}}
}

// editor changes the text of the record that is shown.
func (s *viewState) editor() gowaku.Widget {
	x, id := s.Widget().x, s.Widget().record
	i := slices.IndexFunc(x.now.List.Notes, func(n notes.Note) bool { return n.ID == id })
	if i < 0 {
		return basic.Text{Content: id + " is not in this list."}
	}
	text := x.now.List.Notes[i].Text
	if s.edit != nil {
		text = *s.edit
	}
	return basic.Column{Cross: layout.CrossStretch, Size: layout.MainMin, Spacing: theme.Space8, Children: []gowaku.Widget{
		gowaku.Keyed(id, field.Input{Label: "Text of " + id, Value: text, OnChange: func(v string) { s.SetState(func() { s.edit = &v }) }}),
		basic.HStack(x.panel.Button("Save", control.ButtonNormal, x.write(id, text, nil))),
	}}
}

func (s *viewState) troubleNotice(ctx gowaku.BuildContext) gowaku.Widget {
	x := s.Widget().x
	children := []gowaku.Widget{notice(ctx, x.Instance+" is "+x.trouble.State)}
	if x.trouble.Details != "" {
		link := control.Link{Label: "Details", OnPress: func() { s.SetState(func() { s.details = !s.details }) }}
		if s.details {
			link.Label = "Hide details"
		}
		children = append(children, link)
		if s.details {
			children = append(children, basic.Text{Content: x.trouble.Details, Style: basic.ThemeOf(ctx).Text.Caption})
		}
	}
	return basic.Column{Size: layout.MainMin, Spacing: theme.Space4, Children: children}
}

func notice(ctx gowaku.BuildContext, message string) gowaku.Widget {
	th := basic.ThemeOf(ctx)
	return interact.Semantics{Label: message, Role: semantics.RoleText, Live: semantics.LivePolite, Child: basic.Row{Spacing: theme.Space8, Children: []gowaku.Widget{
		basic.Icon{Path: warning, Size: 18, Color: th.Color.Warning},
		basic.Expanded{Child: basic.Text{Content: message}},
	}}}
}

var warning = icons.Warning()
