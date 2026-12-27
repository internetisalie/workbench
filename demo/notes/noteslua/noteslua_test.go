package noteslua_test

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/noteslua"
	"github.com/internetisalie/workbench/demo/notes/notesui"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"golang.org/x/image/font/gofont/goregular"
)

// shelf has notes that nobody changes, but that can be out of reach.
type shelf struct {
	notes []notes.Note

	mu  sync.Mutex
	err error
}

func (s *shelf) fail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *shelf) List(context.Context) (notes.List, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return notes.List{Notes: s.notes}, s.err
}

func (s *shelf) Changes(context.Context, notes.Position, time.Duration) ([]notes.Change, error) {
	time.Sleep(time.Millisecond)
	_, err := s.List(context.Background())
	return nil, err
}

func (*shelf) Write(context.Context, notes.Request) notes.Result {
	return notes.Result{Outcome: notes.Refused}
}

// page is an extension with a text that belongs to one of the instances, or to none.
type page struct {
	load        *workbench.Load
	owner, text string
}

func (p *page) extension() workbench.Extension {
	return workbench.Extension{Name: "Page", Start: func(l *workbench.Load) error {
		p.load = l
		l.Panel(workbench.PanelOptions{ID: "main", Title: "Page", Icon: icons.File(), Side: workbench.Right,
			Build: func(string) gowaku.Widget { return l.Prose(p.owner, p.text) }})
		return nil
	}}
}

type demo struct {
	*gowakutest.Tester
	t          *testing.T
	bench      *workbench.Workbench
	work, home *shelf
	page       *page
}

func (d *demo) lua() workbench.Extension {
	return noteslua.New(noteslua.Script, time.Millisecond, noteslua.Instance{Name: "Work", Notes: d.work}, noteslua.Instance{Name: "Home", Notes: d.home})
}

func start(t *testing.T) *demo {
	t.Helper()
	d := &demo{t: t, page: &page{text: "Look at NOTE-12."},
		work: &shelf{notes: []notes.Note{{ID: "NOTE-12", Text: "at work"}, {ID: "NOTE-13", Text: "after NOTE-12"}}},
		home: &shelf{notes: []notes.Note{{ID: "NOTE-12", Text: "at home"}}}}
	d.bench = workbench.New(t.Context(), basic.Text{Content: "middle"})
	t.Cleanup(d.bench.Close)
	show := func(name string, service notes.Notes) workbench.Extension {
		return notesui.New(notesui.Options{Instance: name, Icon: icons.Document(), Notes: service, Every: time.Millisecond,
			Trouble: func() notesui.Trouble { return notesui.Trouble{} }})
	}
	for _, ext := range []workbench.Extension{show("Work", d.work), show("Home", d.home), d.page.extension(), d.lua()} {
		if err := d.bench.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	d.Tester = gowakutest.New(t, d.bench.Window(), gowakutest.Options{Width: 1100, Height: 800, Fonts: [][]byte{goregular.TTF}})
	return d
}

func (d *demo) wait(label string, want bool) {
	d.t.Helper()
	d.WaitUntil(func() bool { _, ok := d.Find(label); return ok == want }, 0)
}

func (d *demo) waitLink(label string, want bool) {
	d.t.Helper()
	d.WaitUntil(func() bool { _, ok := d.FindRole(semantics.RoleLink, label); return ok == want }, 0)
}

func (d *demo) press(label string) {
	d.t.Helper()
	d.waitLink(label, true)
	n, _ := d.FindRole(semantics.RoleLink, label)
	d.PressAt(n.Rect.Center())
}

func (d *demo) belongsTo(owner string) {
	d.page.load.Update(func() { d.page.owner = owner })
	d.Settle()
}

func (d *demo) sees(label string, want bool) {
	d.t.Helper()
	if _, ok := d.Find(label); ok != want {
		d.t.Fatalf("%q is shown: %v, want %v\n%s", label, ok, want, d.Dump())
	}
}

func (d *demo) nothingOpened() {
	d.t.Helper()
	d.Settle()
	d.sees("Close Work", false)
	d.sees("Close Home", false)
}

// Proof 12.
func TestLinkInAnotherExtensionsText(t *testing.T) {
	d := start(t)
	d.Tap("Page")
	d.belongsTo("Work")
	d.press("NOTE-12")
	d.belongsTo("Home")
	d.Release()
	d.nothingOpened()

	d.press("NOTE-12")
	d.Release()
	d.sees("Close Home", true)
	d.sees("Close Work", false)
	d.sees("at home", true) // the note itself, below the list
	d.sees("Text of NOTE-12", true)
	d.Tap("Close Home")

	d.belongsTo("")
	d.press("NOTE-12")
	d.Release()
	d.nothingOpened()
	d.sees("NOTE-12 is in:", true)
	d.waitLink("Home", true)
	d.press("Work")
	d.Release()
	d.sees("Close Work", true)
	d.sees("at work", true)
	for _, warning := range d.Warnings() {
		t.Error(warning)
	}
}

// Links follow which instances can be reached.
func TestLinkWhileAnInstanceIsUnreachable(t *testing.T) {
	d := start(t)
	d.Tap("Page")
	d.press("NOTE-12")
	d.Release()
	d.waitLink("Home", true)
	d.press("Work")
	d.work.fail(notes.ErrUnreachable)
	d.wait("NOTE-12 is in:", false) // the choice is gone, and the press with it
	d.Release()
	d.nothingOpened()
	d.press("NOTE-12") // which only Home has now
	d.Release()
	d.sees("at home", true)
	d.Tap("Close Home")

	d.belongsTo("Work") // Home is no replacement for it
	d.waitLink("NOTE-12", false)
	d.work.fail(nil)
	d.waitLink("NOTE-12", true)
}

// Proof 5.
func TestUnloadTakesTheLuaExtensionOnly(t *testing.T) {
	d := start(t)
	d.WaitUntil(func() bool { n, ok := d.FindRole(semantics.RoleButton, "Mentions"); return ok && n.Value == "1" }, 0)
	command := func() (found bool) {
		d.Key(input.KeyP, input.ModControl|input.ModShift)
		d.Type("mentions")
		_, found = d.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, "Show mentions") })
		d.Key(input.KeyEnter, 0)
		if !found {
			d.Key(input.KeyEscape, 0)
		}
		return found
	}
	if !command() {
		t.Fatal("there is no command")
	}
	d.sees("Close Mentions", true)
	if err := d.bench.Open("Work", notesui.Panel, "NOTE-13"); err != nil {
		t.Fatal(err)
	}
	d.wait("Text of NOTE-13", true)
	d.Tap("New note")
	d.Type("half a thought")
	d.press("NOTE-12")
	d.bench.Unload(noteslua.Name)
	d.Settle()
	d.Release()
	d.Settle()

	d.sees("Mentions", false)
	d.sees("Close Mentions", false)
	d.sees("Text of NOTE-13", true) // the press opened nothing
	d.waitLink("NOTE-12", false)
	if command() {
		t.Fatal("the command is still there")
	}
	if n, ok := d.FindRole(semantics.RoleTextField, "New note"); !ok || n.Value != "half a thought" {
		t.Fatalf("the Go extension was touched\n%s", d.Dump())
	}

	if err := d.bench.Load(d.lua()); err != nil {
		t.Fatal(err)
	}
	d.press("NOTE-12")
	d.Release()
	d.sees("Text of NOTE-12", true)
}

// However much mentions other notes, the panel shows some of it and the links stay.
func TestMoreMentionsThanFit(t *testing.T) {
	for name, c := range map[string]struct {
		notes, size int
		left        string
	}{
		"many": {1100, 10, "too many: 600"},
		"long": {500, 600, "too many: 215"},
		"huge": {1, 300_000, "too many: 1"},
	} {
		t.Run(name, func(t *testing.T) {
			d := start(t)
			d.bench.Unload(noteslua.Name)
			d.home = &shelf{notes: []notes.Note{{ID: "NOTE-12", Text: "at home"}}}
			d.work = &shelf{}
			for i := range c.notes {
				d.work.notes = append(d.work.notes, notes.Note{ID: fmt.Sprintf("NOTE-%d", 1+i*100), Text: "NOTE-12 " + strings.Repeat("x", c.size-8)})
			}
			if err := d.bench.Load(d.lua()); err != nil {
				t.Fatal(err)
			}
			d.WaitUntil(func() bool {
				n, ok := d.FindRole(semantics.RoleButton, "Mentions")
				return ok && n.Value == strconv.Itoa(c.notes)
			}, 0)
			d.Tap("Mentions")
			if _, ok := d.FindFunc(func(n *gowakutest.Node) bool { return strings.HasSuffix(n.Label, c.left) }); !ok {
				dump := d.Dump()
				t.Fatal(dump[:min(len(dump), 4000)])
			}
			d.waitLink("NOTE-1", true)
		})
	}
}
