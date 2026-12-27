package workbench_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/control"
	"github.com/bankai-tensei/gowaku/widgets/field"
	"github.com/bankai-tensei/gowaku/widgets/interact"
	"golang.org/x/image/font/gofont/goregular"
)

// open returns a workbench in a window, with exts loaded.
func open(t *testing.T, exts ...workbench.Extension) (*workbench.Workbench, *gowakutest.Tester) {
	t.Helper()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	for _, ext := range exts {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	return w, gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Fonts: [][]byte{goregular.TTF}})
}

func sees(t *testing.T, tt *gowakutest.Tester, label string, want bool) {
	t.Helper()
	if _, ok := tt.Find(label); ok != want {
		t.Fatalf("%q is shown: %v, want %v\n%s", label, ok, want, tt.Dump())
	}
}

// answered waits until a request was accepted, which leaves nothing behind.
func answered(t *testing.T, tt *gowakutest.Tester) {
	t.Helper()
	tt.WaitUntil(func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }, 0)
	for _, label := range []string{"accepted", "Dismiss", "Ask again"} {
		sees(t, tt, label, false)
	}
}

// containing reports whether some node's label contains part.
func containing(tt *gowakutest.Tester, part string) bool {
	_, ok := tt.FindFunc(func(n *gowakutest.Node) bool { return strings.Contains(n.Label, part) })
	return ok
}

// records is an extension with a panel that shows a record and a button that writes to it.
type records struct {
	panel  *workbench.Panel
	writes atomic.Int32
	target atomic.Value
	do     func(ctx context.Context, number string) workbench.Result // instead of accepting
	then   func(workbench.Result)
}

func (r *records) extension(name string, side workbench.Side) workbench.Extension {
	return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
		r.panel = l.Panel(workbench.PanelOptions{ID: "main", Title: name, Icon: icons.File(), Side: side,
			Build: func(record string) gowaku.Widget {
				return basic.VStack(
					basic.Text{Content: name + " shows " + record},
					r.panel.Button("Write", control.ButtonNormal, r.request(record)),
				)
			}})
		return nil
	}}
}

func (r *records) request(record string) workbench.Request {
	return workbench.Request{Title: "Write " + record, Record: record, Then: r.then,
		Do: func(ctx context.Context, number string) workbench.Result {
			r.writes.Add(1)
			r.target.Store(record)
			if r.do != nil {
				return r.do(ctx, number)
			}
			return workbench.Result{Outcome: workbench.Accepted}
		}}
}

// Proof 3, for any record.
func TestTargetReplacedDuringPress(t *testing.T) {
	r := new(records)
	w, tt := open(t, r.extension("Files", workbench.Left))
	if err := w.Open("Files", "main", "A"); err != nil {
		t.Fatal(err)
	}
	tt.Settle()
	tt.Press("Write")
	r.panel.Open("B")
	tt.Pump()
	tt.Release()
	sees(t, tt, "Files shows B", true)
	if n := r.writes.Load(); n != 0 {
		t.Fatalf("%d writes, the last to %v", n, r.target.Load())
	}

	tt.Tap("Write")
	answered(t, tt)
	if r.writes.Load() != 1 || r.target.Load() != "B" {
		t.Fatalf("a fresh press wrote %d times, to %v", r.writes.Load(), r.target.Load())
	}
}

// The host's own check, for a request that outlived what it was made for.
func TestRequestForWhatIsNotShownIsRefused(t *testing.T) {
	r := new(records)
	w, tt := open(t, r.extension("Files", workbench.Left))
	old := r.request("A")
	r.panel.Open("B")
	r.panel.Submit(old)
	tt.Settle()
	sees(t, tt, "refused: A is no longer shown", true)
	tt.Tap("Dismiss")
	sees(t, tt, "refused: A is no longer shown", false)

	r.panel.Open("A")
	r.panel.Close()
	r.panel.Submit(old)
	r.panel.Open("A")
	tt.Settle()
	sees(t, tt, "refused: the panel is closed", true)

	w.Unload("Files")
	r.panel.Submit(old)
	r.panel.Open("A")
	tt.Settle()
	sees(t, tt, "Files shows A", false)
	if n := r.writes.Load(); n != 0 {
		t.Fatalf("%d writes", n)
	}
}

// Proof 4, for any request.
func TestAnswerAfterThePanelWasClosed(t *testing.T) {
	answer := make(chan workbench.Result)
	r := &records{do: func(context.Context, string) workbench.Result { return <-answer }}
	r.then = func(workbench.Result) { r.panel.Open("the new record") }
	_, tt := open(t, r.extension("Files", workbench.Left))
	r.panel.Open("A")
	tt.Settle()
	tt.Tap("Write")
	sees(t, tt, "waiting for an answer", true)
	tt.Tap("Write") // still waiting, so this is no second request
	tt.Tap("Close Files")
	answer <- workbench.Result{Outcome: workbench.Accepted}
	for range 20 { // long enough for the answer to come in
		time.Sleep(5 * time.Millisecond)
		tt.Pump()
	}
	sees(t, tt, "Close Files", false)
	tt.Tap("Files")
	tt.WaitUntil(func() bool { _, ok := tt.Find("accepted"); return ok }, 0)
	sees(t, tt, "Dismiss", false)
	tt.Tap("Close Files")
	tt.Tap("Files")
	sees(t, tt, "accepted", false)
	sees(t, tt, "Files shows A", true)
	if n := r.writes.Load(); n != 1 {
		t.Fatalf("%d writes, want 1", n)
	}
}

func TestUnknownIsRepeatedOnlyOnRequest(t *testing.T) {
	var numbers []string
	results := []workbench.Result{{Outcome: workbench.Unknown, Reason: "no answer"}, {Outcome: workbench.Refused, Reason: "not let in"}, {Outcome: workbench.Accepted}}
	r := new(records)
	r.do = func(_ context.Context, number string) workbench.Result {
		numbers = append(numbers, number)
		return results[len(numbers)-1]
	}
	_, tt := open(t, r.extension("Files", workbench.Left))
	r.panel.Open("A")
	tt.Settle()
	shows := func(label string) {
		t.Helper()
		tt.WaitUntil(func() bool { _, ok := tt.Find(label); return ok }, 0)
	}
	tt.Tap("Write")
	shows("It is not known whether the change was saved.")
	sees(t, tt, "no answer", false)
	tt.Tap("Details")
	sees(t, tt, "no answer", true)
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
	tt.Tap("Hide details")
	sees(t, tt, "no answer", false)
	r.panel.Open("B") // the request keeps its own target
	tt.Settle()
	tt.Tap("Ask again")
	shows("It is not known whether the change was saved.")
	tt.Tap("Details")
	sees(t, tt, "not let in", true)
	tt.Tap("Ask again")
	answered(t, tt)
	if len(numbers) != 3 || numbers[0] != numbers[1] || numbers[1] != numbers[2] || r.target.Load() != "A" {
		t.Fatalf("numbers %v, target %v", numbers, r.target.Load())
	}
}

// Proof 6: while starting, while drawing, and in what the host calls later.
func TestFailingExtensionIsContained(t *testing.T) {
	works := new(records)
	w, tt := open(t, works.extension("Files", workbench.Right))
	panel := func(l *workbench.Load, title string, build func(string) gowaku.Widget) {
		l.Panel(workbench.PanelOptions{ID: "main", Title: title, Icon: icons.File(), Build: build})
	}
	fine := func(string) gowaku.Widget { return basic.Text{Content: "fine"} }

	if err := w.Load(workbench.Extension{Name: "Error", Start: func(l *workbench.Load) error {
		l.Command(workbench.Command{Name: "Left over", Run: func() {}})
		return errors.New("no disk")
	}}); err == nil {
		t.Fatal("Load hides the error")
	}
	if err := w.Load(workbench.Extension{Name: "Panic", Start: func(*workbench.Load) error { panic("no luck") }}); err == nil {
		t.Fatal("Load hides the panic")
	}
	var later *workbench.Load
	for _, ext := range []workbench.Extension{
		{Name: "Drawing", Start: func(l *workbench.Load) error {
			panel(l, "Drawing", func(string) gowaku.Widget { panic("no pencil") })
			return nil
		}},
		{Name: "Updating", Start: func(l *workbench.Load) error { later = l; panel(l, "Updating", fine); return nil }},
		{Name: "Commanding", Start: func(l *workbench.Load) error {
			panel(l, "Commanding", fine)
			l.Command(workbench.Command{Name: "Break", Shortcut: interact.Shortcut{Key: input.KeyF1}, Run: func() { panic("no command") }})
			return nil
		}},
		{Name: "Working", Start: func(l *workbench.Load) error {
			panel(l, "Working", fine)
			l.Go(func(context.Context) { panic("no work") })
			return nil
		}},
	} {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	later.Update(func() { panic("no news") })
	tt.Settle()
	tt.Key(input.KeyF1, 0)

	for title, reason := range map[string]string{
		"Error": "no disk", "Panic": "no luck", "Drawing": "no pencil", "Updating": "no news", "Commanding": "no command", "Working": "no work",
	} {
		tt.Tap(title)
		tt.WaitUntil(func() bool { return containing(tt, reason) }, 0)
		sees(t, tt, title+" has failed.", true)
	}
	sees(t, tt, "home", true)
	tt.Tap("Files")
	tt.Tap("Write")
	answered(t, tt)
}

func TestUnloadTakesEverythingAway(t *testing.T) {
	kept := new(records)
	var ran int
	var load *workbench.Load
	ext := workbench.Extension{Name: "Gone", Start: func(l *workbench.Load) error {
		load = l
		p := l.Panel(workbench.PanelOptions{ID: "main", Title: "Gone", Icon: icons.File(), Build: func(string) gowaku.Widget { return basic.Text{Content: "body"} }})
		l.Command(workbench.Command{Name: "Run it", Shortcut: interact.Shortcut{Key: input.KeyF1}, Run: func() { ran++; p.Open("") }})
		workbench.Declare(l, "Loud", false)
		return nil
	}}
	w, tt := open(t, ext, kept.extension("Files", workbench.Right))
	tt.Key(input.KeyF1, 0)
	sees(t, tt, "body", true)

	w.Unload("Gone")
	load.Update(func() { ran++ })
	tt.Settle()
	tt.Key(input.KeyF1, 0)
	if ran != 1 {
		t.Fatalf("ran %d times", ran)
	}
	sees(t, tt, "Gone", false)
	sees(t, tt, "body", false)
	tt.Tap("Settings")
	sees(t, tt, "Loud", false)
	tt.Tap("Files")
	sees(t, tt, "Files shows ", true)

	if err := w.Load(ext); err != nil {
		t.Fatal(err)
	}
	tt.Settle()
	tt.Tap("Gone")
	sees(t, tt, "body", true)
}

func TestCommandsAndFocus(t *testing.T) {
	r := new(records)
	w, tt := open(t, r.extension("Files", workbench.Left))
	key := interact.Shortcut{Key: input.Key1, Modifiers: input.ModControl}
	show := func(l *workbench.Load) error {
		p := l.Panel(workbench.PanelOptions{ID: "main", Title: "Form", Icon: icons.Edit(), Side: workbench.Right,
			Build: func(string) gowaku.Widget { return field.Input{Label: "Name"} }})
		l.Command(workbench.Command{Name: "Show form", Shortcut: key, Run: func() { p.Open("") }})
		return nil
	}
	if err := w.Load(workbench.Extension{Name: "Form", Start: show}); err != nil {
		t.Fatal(err)
	}
	if err := w.Load(workbench.Extension{Name: "Second", Start: show}); err == nil {
		t.Fatal("a shortcut that is taken was accepted")
	}
	tt.Settle()
	tt.Tap("Files")
	before := tt.Tree().Focused()
	tt.Key(input.Key1, input.ModControl)
	sees(t, tt, "Close Form", true)
	if tt.Tree().Focused() == before {
		t.Fatal("the panel did not take the keyboard")
	}
	tt.Key(input.KeyEscape, 0)
	sees(t, tt, "Close Form", false)
	if tt.Tree().Focused() != before {
		t.Fatal("the keyboard did not go back")
	}

	tt.Key(input.KeyP, input.ModControl|input.ModShift)
	tt.Type("form")
	tt.Key(input.KeyEnter, 0)
	sees(t, tt, "Close Form", true)
}

func TestSettingsAndCount(t *testing.T) {
	var loud *workbench.Setting[bool]
	var name *workbench.Setting[string]
	var size *workbench.Setting[float64]
	var panel *workbench.Panel
	ext := workbench.Extension{Name: "Radio", Start: func(l *workbench.Load) error {
		loud = workbench.Declare(l, "Loud", false)
		name = workbench.Declare(l, "Station", "one")
		size = workbench.Declare(l, "Volume", 5.0)
		panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Radio", Icon: icons.Star(), Build: func(string) gowaku.Widget { return nil }})
		panel.SetCount(3)
		return nil
	}}
	w, tt := open(t, ext)
	if n, _ := tt.FindRole(semantics.RoleButton, "Radio"); n == nil || n.Value != "3" {
		t.Fatalf("the count is not on the button of the closed panel\n%s", tt.Dump())
	}
	if loud.Value() || name.Value() != "one" || size.Value() != 5 {
		t.Fatal("wrong defaults")
	}
	tt.Tap("Settings")
	tt.Tap("Loud")
	tt.Tap("Station")
	tt.Type("!")
	tt.Tap("Volume")
	tt.Key(input.KeyUp, 0)
	check := func() {
		t.Helper()
		if !loud.Value() || !strings.Contains(name.Value(), "!") || size.Value() != 6 {
			t.Fatalf("%v %q %v", loud.Value(), name.Value(), size.Value())
		}
	}
	check()
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
	w.Unload("Radio")
	if err := w.Load(ext); err != nil {
		t.Fatal(err)
	}
	check()
}
