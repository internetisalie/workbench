package workbench_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku"
	"github.com/bankai-tensei/gowaku/core"
	"github.com/bankai-tensei/gowaku/geom"
	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/layout"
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
	state  func(workbench.Result)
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
	return workbench.Request{Title: "Write " + record, Record: record, Then: r.then, State: r.state,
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

// An acceptance that the opening which asked did not show stays until it is dismissed,
// over later submissions and reopenings, and the view does not hear of it.
func TestAnswerAfterThePanelWasClosed(t *testing.T) {
	for _, reopened := range []bool{false, true} {
		name := "answered while closed"
		if reopened {
			name = "answered after reopening"
		}
		t.Run(name, func(t *testing.T) { answerNotShown(t, reopened) })
	}
}

func answerNotShown(t *testing.T, reopened bool) {
	answer := make(chan workbench.Result)
	var heard []workbench.Outcome
	thens := 0
	r := &records{do: func(context.Context, string) workbench.Result { return <-answer }}
	r.then = func(workbench.Result) { thens++ }
	r.state = func(result workbench.Result) { heard = append(heard, result.Outcome) }
	_, tt := open(t, r.extension("Files", workbench.Left))
	r.panel.Open("A")
	tt.Settle()
	settled := func(outcomes int) { tt.WaitUntil(func() bool { return len(heard) == outcomes }, 0) }
	tt.Tap("Write")
	tt.Tap("Close Files")
	if reopened {
		tt.Tap("Files")
		sees(t, tt, "waiting for an answer", true)
	}
	answer <- workbench.Result{Outcome: workbench.Accepted}
	settled(2)
	if !reopened {
		sees(t, tt, "Close Files", false)
		tt.Tap("Files")
	}
	for range 2 {
		tt.Tap("Close Files")
		tt.Tap("Files")
		sees(t, tt, "accepted", true)
	}
	r.panel.Submit(r.request("stale"))
	tt.Tap("Write")
	answer <- workbench.Result{Outcome: workbench.Accepted}
	settled(5)
	if n := count(tt, "accepted"); n != 1 {
		t.Fatalf("%d accepted rows\n%s", n, tt.Dump())
	}
	tt.TapAt(tt.FindAll("Dismiss")[0].Rect.Center())
	sees(t, tt, "accepted", false)
	sees(t, tt, "refused: stale is no longer shown", true)
	want := []workbench.Outcome{workbench.Waiting, workbench.Accepted, workbench.Refused, workbench.Waiting, workbench.Accepted}
	if !slices.Equal(heard, want) || thens != 1 || r.writes.Load() != 2 {
		t.Fatalf("heard %v, %d views told, %d writes", heard, thens, r.writes.Load())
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
	shows("It is not known whether this was done.")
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
	shows("It is not known whether this was done.")
	tt.Tap("Details")
	sees(t, tt, "not let in", true)
	tt.Tap("Ask again")
	answered(t, tt)
	if len(numbers) != 3 || numbers[0] != numbers[1] || numbers[1] != numbers[2] || r.target.Load() != "A" {
		t.Fatalf("numbers %v, target %v", numbers, r.target.Load())
	}
}

// editor is an extension with whatever body a test needs. Its requests wait for an answer.
type editor struct {
	panel   *workbench.Panel
	mu      sync.Mutex
	done    []string
	answers chan workbench.Result
}

func newEditor(t *testing.T, body func(e *editor, record string) gowaku.Widget) (*editor, *gowakutest.Tester) {
	t.Helper()
	e := &editor{answers: make(chan workbench.Result)}
	_, tt := open(t, workbench.Extension{Name: "Files", Start: func(l *workbench.Load) error {
		e.panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Files", Icon: icons.File(),
			Build: func(record string) gowaku.Widget { return body(e, record) }})
		return nil
	}})
	e.panel.Open("")
	tt.Settle()
	return e, tt
}

// does returns what a request does: it notes what, and waits for the test to answer.
func (e *editor) does(what string) func(context.Context, string) workbench.Result {
	return func(context.Context, string) workbench.Result {
		e.mu.Lock()
		e.done = append(e.done, what)
		e.mu.Unlock()
		return <-e.answers
	}
}

func (e *editor) did(t *testing.T, want ...string) {
	t.Helper()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !slices.Equal(e.done, want) {
		t.Fatalf("done: %q, want %q", e.done, want)
	}
}

func count(tt *gowakutest.Tester, label string) int { return len(tt.FindAll(label)) }

// One record saved twice: the second time waits for the first.
func TestOneRequestAtATimeForATarget(t *testing.T) {
	text := "v1"
	var heard []workbench.Outcome
	save := func(e *editor) workbench.Request {
		return workbench.Request{Title: "Save A", Target: "A", Do: e.does(text), Then: func(r workbench.Result) { heard = append(heard, r.Outcome) }}
	}
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, save(e))
	})
	tt.Tap("Save")
	text = "v2"
	e.panel.Open("")
	tt.Settle()
	if n, _ := tt.Find("Save"); n.State&semantics.Disabled == 0 {
		t.Fatal("the button can be pressed while the first request waits")
	}
	tt.Tap("Save")
	if n := count(tt, "Save A"); n != 1 {
		t.Fatalf("%d requests", n)
	}
	e.panel.Submit(save(e)) // around the button, it is refused where the user sees it
	tt.Settle()
	const refused = "refused: an earlier request for the same is still waiting for its answer"
	sees(t, tt, refused, true)

	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered := func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }
	tt.WaitUntil(answered, 0)
	tt.Tap("Save")
	sees(t, tt, refused, true) // until it is dismissed
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	tt.WaitUntil(answered, 0)
	e.did(t, "v1", "v2")
	if len(heard) != 2 {
		t.Fatalf("heard %v", heard)
	}
	sees(t, tt, refused, true)
	tt.Tap("Dismiss")
	sees(t, tt, refused, false)
}

// Rows are told apart by their target, not by the title of the request.
func TestRowsAreTargets(t *testing.T) {
	rows := []string{"x", "y"}
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		var buttons []gowaku.Widget
		for _, row := range rows {
			buttons = append(buttons, e.panel.Button("Delete", control.ButtonNormal, workbench.Request{Title: "Delete the row", Target: row, Do: e.does(row)}))
		}
		return basic.VStack(buttons...)
	})
	for _, n := range tt.FindAll("Delete") { // the same title, but two targets
		tt.TapAt(n.Rect.Center())
	}
	tt.WaitUntil(func() bool { e.mu.Lock(); defer e.mu.Unlock(); slices.Sort(e.done); return len(e.done) == 2 }, time.Second)
	e.did(t, "x", "y")
	if n := count(tt, "waiting for an answer"); n != 2 {
		t.Fatalf("%d requests wait", n)
	}
	for range 2 {
		e.answers <- workbench.Result{Outcome: workbench.Accepted}
	}
	answered(t, tt)

	tt.Press("Delete")
	rows = []string{"z", "y"}
	e.panel.Open("")
	tt.Pump()
	tt.Release()
	tt.Settle()
	sees(t, tt, "Delete the row", false)
	e.did(t, "x", "y")
}

// A request without a target is about its record.
func TestRecordIsTheTargetIfNoneIsNamed(t *testing.T) {
	e, tt := newEditor(t, func(e *editor, record string) gowaku.Widget {
		return basic.VStack(
			e.panel.Button("Save", control.ButtonNormal, workbench.Request{Title: "Save A", Record: record, Do: e.does("save")}),
			e.panel.Button("Delete", control.ButtonNormal, workbench.Request{Title: "Delete A", Target: "A", Do: e.does("delete")}),
		)
	})
	e.panel.Open("A")
	tt.Settle()
	tt.Tap("Save")
	tt.Tap("Delete")
	sees(t, tt, "Delete A", false)
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	tt.Tap("Delete")
	tt.Tap("Save")
	sees(t, tt, "Save A", false)
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	e.did(t, "save", "delete")
}

// A request that never answers blocks its target only until the extension is loaded again.
func TestNewLoadingIsNotBlocked(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	r := new(records)
	r.do = func(context.Context, string) workbench.Result {
		if r.writes.Load() == 1 {
			<-never
		}
		return workbench.Result{Outcome: workbench.Accepted}
	}
	ext := r.extension("Files", workbench.Left)
	w, tt := open(t, ext)
	r.panel.Open("A")
	tt.Settle()
	tt.Tap("Write")
	tt.WaitUntil(func() bool { return r.writes.Load() == 1 }, time.Second)
	w.Unload("Files")
	if err := w.Load(ext); err != nil {
		t.Fatal(err)
	}
	r.panel.Open("A")
	tt.Settle()
	tt.Tap("Write")
	tt.WaitUntil(func() bool { return r.writes.Load() == 2 && len(tt.FindAll("waiting for an answer")) == 1 }, time.Second)
}

func TestButtonKeepsTheKeyboard(t *testing.T) {
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, workbench.Request{Title: "Save A", Target: "A", Do: e.does("save")})
	})
	focused := func() bool {
		n, ok := tt.Find("Save")
		return ok && n.State&semantics.Focused != 0
	}
	for range 10 {
		if focused() {
			break
		}
		tt.Key(input.KeyTab, 0)
	}
	tt.Key(input.KeyEnter, 0)
	if !focused() {
		t.Fatalf("the keyboard is lost while the request waits\n%s", tt.Dump())
	}
	tt.Key(input.KeyEnter, 0) // does nothing
	if n := count(tt, "Save A"); n != 1 {
		t.Fatalf("%d requests", n)
	}
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	if !focused() {
		t.Fatal("the keyboard is lost after the answer")
	}
	tt.Key(input.KeyEnter, 0)
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	e.did(t, "save", "save")
}

func TestAskingAgainTwiceIsOnce(t *testing.T) {
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, workbench.Request{Title: "Save A", Target: "A", Do: e.does("save")})
	})
	tt.Tap("Save")
	e.answers <- workbench.Result{Outcome: workbench.Unknown}
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)

	again, _ := tt.Find("Ask again")
	for _, kind := range []core.PointerKind{core.PointerDown, core.PointerUp, core.PointerDown, core.PointerUp} { // with no frame between
		tt.Tree().DispatchPointer(core.PointerEvent{Kind: kind, Pos: again.Rect.Center(), Button: input.ButtonPrimary})
	}
	tt.Settle()
	e.answers <- workbench.Result{Outcome: workbench.Unknown}
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	e.did(t, "save", "save")

	tt.Tap("Save") // the unknown one stays, and waits its turn
	sees(t, tt, "It is not known whether this was done.", true)
	sees(t, tt, "Ask again", false)
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	sees(t, tt, "It is not known whether this was done.", true)
}

// A press of Dismiss that follows one of Ask again leaves the row, which waits again.
func TestDismissAfterAskingAgainDoesNothing(t *testing.T) {
	var heard []workbench.Outcome
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, workbench.Request{Title: "Save A", Target: "A", Do: e.does("save"),
			State: func(r workbench.Result) { heard = append(heard, r.Outcome) }})
	})
	tt.Tap("Save")
	e.answers <- workbench.Result{Outcome: workbench.Unknown}
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	again, _ := tt.Find("Ask again")
	dismiss, _ := tt.Find("Dismiss")
	for _, at := range []geom.Offset{again.Rect.Center(), dismiss.Rect.Center()} { // with no frame between
		for _, kind := range []core.PointerKind{core.PointerDown, core.PointerUp} {
			tt.Tree().DispatchPointer(core.PointerEvent{Kind: kind, Pos: at, Button: input.ButtonPrimary})
		}
	}
	tt.Settle()
	sees(t, tt, "waiting for an answer", true)
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	want := []workbench.Outcome{workbench.Waiting, workbench.Unknown, workbench.Waiting, workbench.Accepted}
	if !slices.Equal(heard, want) {
		t.Fatalf("heard %q, want %q", heard, want)
	}
}

// A press of Ask again that follows one of Dismiss does not send the request, which is gone.
func TestAskingAgainAfterDismissDoesNothing(t *testing.T) {
	var heard []workbench.Outcome
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, workbench.Request{Title: "Save A", Target: "A", Do: e.does("save"),
			State: func(r workbench.Result) { heard = append(heard, r.Outcome) }})
	})
	tt.Tap("Save")
	e.answers <- workbench.Result{Outcome: workbench.Unknown}
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	again, _ := tt.Find("Ask again")
	dismiss, _ := tt.Find("Dismiss")
	for _, at := range []geom.Offset{dismiss.Rect.Center(), again.Rect.Center()} { // with no frame between
		for _, kind := range []core.PointerKind{core.PointerDown, core.PointerUp} {
			tt.Tree().DispatchPointer(core.PointerEvent{Kind: kind, Pos: at, Button: input.ButtonPrimary})
		}
	}
	tt.Settle()
	want := []workbench.Outcome{workbench.Waiting, workbench.Unknown, ""}
	if !slices.Equal(heard, want) {
		t.Fatalf("heard %q, want %q", heard, want)
	}
}

// The view hears only of what it asked for itself, at the record it still shows.
func TestThenIsForTheViewThatAsked(t *testing.T) {
	var heard int
	e, tt := newEditor(t, func(e *editor, record string) gowaku.Widget {
		return e.panel.Button("Save", control.ButtonNormal, workbench.Request{
			Title: "Save", Record: record, Do: e.does(record), Then: func(workbench.Result) { heard++ },
		})
	})
	show := func(record string) { e.panel.Open(record); tt.Settle() }
	show("A")
	tt.Tap("Save")
	show("B")
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	if heard != 0 {
		t.Fatal("B heard of A")
	}

	tt.Tap("Save")
	tt.Tap("Close Files")
	e.answers <- workbench.Result{Outcome: workbench.Unknown}
	tt.Tap("Files")
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	tt.Tap("Ask again")
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	tt.WaitUntil(func() bool { _, ok := tt.Find("accepted"); return ok }, 0)
	tt.Tap("Dismiss") // no opening that asked has shown it
	answered(t, tt)
	if heard != 0 {
		t.Fatal("a new view heard of what the old one asked for")
	}
	tt.Tap("Save")
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	if heard != 1 {
		t.Fatalf("heard %d times", heard)
	}
}

func TestPanicInARequestIsUnknown(t *testing.T) {
	r := &records{do: func(context.Context, string) workbench.Result { panic("no ink") }}
	_, tt := open(t, r.extension("Files", workbench.Left))
	r.panel.Open("A")
	tt.Settle()
	tt.Tap("Write")
	tt.WaitUntil(func() bool { _, ok := tt.Find("Ask again"); return ok }, 0)
	sees(t, tt, "It is not known whether this was done.", true)
	tt.Tap("Details")
	sees(t, tt, "panic: no ink", true)
	sees(t, tt, "Files shows A", true)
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
	var later, below *workbench.Load
	var ran int
	cancelled := make(chan struct{})
	for _, ext := range []workbench.Extension{
		{Name: "Drawing", Start: func(l *workbench.Load) error {
			panel(l, "Drawing", func(string) gowaku.Widget { panic("no pencil") })
			return nil
		}},
		{Name: "Below", Start: func(l *workbench.Load) error {
			below = l
			panel(l, "Below", func(string) gowaku.Widget { return broken{} })
			l.Command(workbench.Command{Name: "Gone with it", Shortcut: interact.Shortcut{Key: input.KeyF2}, Run: func() { ran++ }})
			l.Go(func(ctx context.Context) { <-ctx.Done(); close(cancelled) })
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
		"Error": "no disk", "Panic": "no luck", "Drawing": "no pencil", "Below": "no paper",
		"Updating": "no news", "Commanding": "no command", "Working": "no work",
	} {
		tt.Tap(title)
		tt.WaitUntil(func() bool { return containing(tt, reason) }, 0)
		sees(t, tt, title+" has failed.", true)
	}
	sees(t, tt, "home", true)
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the work of a failed drawing goes on")
	}
	below.Update(func() { ran++ })
	tt.Key(input.KeyF2, 0)
	if ran != 0 {
		t.Fatalf("a failed drawing is called %d times", ran)
	}
	tt.Tap("Files")
	tt.Tap("Write")
	answered(t, tt)
}

// broken is a widget whose drawing panics, below the one that the extension returns.
type broken struct{ gowaku.StatelessBase }

func (broken) Build(gowaku.BuildContext) gowaku.Widget { panic("no paper") }

func TestUnloadTakesEverythingAway(t *testing.T) {
	kept := new(records)
	var ran int
	var load *workbench.Load
	ended := make(chan struct{}, 2)
	ext := workbench.Extension{Name: "Gone", Start: func(l *workbench.Load) error {
		load = l
		l.Go(func(ctx context.Context) { <-ctx.Done(); ended <- struct{}{} })
		p := l.Panel(workbench.PanelOptions{ID: "main", Title: "Gone", Icon: icons.File(), Build: func(string) gowaku.Widget { return basic.Text{Content: "body"} }})
		l.Command(workbench.Command{Name: "Run it", Shortcut: interact.Shortcut{Key: input.KeyF1}, Run: func() { ran++; p.Open("") }})
		workbench.Declare(l, "Loud", false)
		return nil
	}}
	w, tt := open(t, ext, kept.extension("Files", workbench.Right))
	tt.Key(input.KeyF1, 0)
	sees(t, tt, "body", true)

	w.Unload("Gone")
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the background work goes on")
	}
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

// The smallest window shows both rails and what is on them.
func TestSmallestWindow(t *testing.T) {
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	broken := func(name string, side workbench.Side) {
		if w.Load(workbench.Extension{Name: name, Side: side, Start: func(*workbench.Load) error { return errors.New("no luck") }}) == nil {
			t.Fatal("Load hides the error")
		}
	}
	broken("Left one", workbench.Left)
	broken("Right one", workbench.Right)
	r := new(records)
	if err := w.Load(r.extension("Files", workbench.Right)); err != nil {
		t.Fatal(err)
	}
	r.panel.SetCount(1234)
	size := workbench.MinSize
	tt := gowakutest.New(t, w.Window(), gowakutest.Options{Width: size.W, Height: size.H, Fonts: [][]byte{goregular.TTF}})
	tt.Tap("Left one")
	tt.Tap("Right one")
	left, _ := tt.FindRole(semantics.RoleButton, "Left one")
	right, _ := tt.FindRole(semantics.RoleButton, "Files")
	count, ok := tt.Find("99+")
	if !ok || left.Rect.X > 48 || right.Rect.X < size.W-48 || right.Rect.X+right.Rect.W > size.W ||
		count.Rect.X < right.Rect.X || count.Rect.X+count.Rect.W > right.Rect.X+right.Rect.W || count.Rect.Y < right.Rect.Y {
		t.Fatal(tt.Dump())
	}
	tt.Tap("Close Left one")
	tt.Tap("Close Right one")
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}

func TestPanelScrolls(t *testing.T) {
	pressed := false
	_, tt := open(t, workbench.Extension{Name: "Long", Start: func(l *workbench.Load) error {
		l.Panel(workbench.PanelOptions{ID: "main", Title: "Long", Icon: icons.File(), Build: func(string) gowaku.Widget {
			return basic.VStack(basic.SizedBox{Height: 3000}, control.Button{Label: "Last", OnPress: func() { pressed = true }})
		}})
		return nil
	}})
	tt.Tap("Long")
	title, _ := tt.FindRole(semantics.RoleHeading, "Long")
	below := title.Rect.Center()
	below.Y += 100
	tt.ScrollAt(below, 0, -100, 0)
	tt.Tap("Last")
	if !pressed {
		t.Fatal("the end of the panel is out of reach")
	}
	tt.Tap("Close Long") // which did not scroll away
}

// A Fill has the panel's height, also above the row of a request.
func TestFillTakesThePanelsHeight(t *testing.T) {
	var panel *workbench.Panel
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	err := w.Load(workbench.Extension{Name: "Tall", Start: func(l *workbench.Load) error {
		panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Tall", Icon: icons.File(), Build: func(string) gowaku.Widget {
			return workbench.Fill{Child: basic.Column{Cross: layout.CrossStart, Children: []gowaku.Widget{
				basic.Text{Content: "at the top"},
				basic.Expanded{Child: basic.SizedBox{}},
				basic.Text{Content: "at the end"},
			}}}
		}})
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	size := workbench.MinSize
	tt := gowakutest.New(t, w.Window(), gowakutest.Options{Width: size.W, Height: size.H, Fonts: [][]byte{goregular.TTF}})
	tt.Tap("Tall")
	end := func() float32 {
		t.Helper()
		n, ok := tt.Find("at the end")
		if !ok {
			t.Fatal(tt.Dump())
		}
		return n.Rect.Y + n.Rect.H
	}
	const padding = 12
	if got, want := end(), size.H-padding; got != want {
		t.Fatalf("the content ends at %v, want %v\n%s", got, want, tt.Dump())
	}
	panel.Submit(workbench.Request{Title: "Ask", Do: func(context.Context, string) workbench.Result {
		return workbench.Result{Outcome: workbench.Refused, Reason: "no"}
	}})
	tt.WaitUntil(func() bool { _, ok := tt.Find("refused: no"); return ok }, 0)
	requests, ok := tt.Find("Requests")
	if !ok || end() != requests.Rect.Y-padding {
		t.Fatalf("the content ends at %v, above requests at %v\n%s", end(), requests.Rect.Y, tt.Dump())
	}
}

// A panel that builds nothing fails its extension, and no other.
func TestAPanelWithoutContentFails(t *testing.T) {
	works := new(records)
	w, tt := open(t, works.extension("Files", workbench.Right))
	if err := w.Load(workbench.Extension{Name: "Empty", Start: func(l *workbench.Load) error {
		l.Panel(workbench.PanelOptions{ID: "main", Title: "Empty", Icon: icons.File(), Build: func(string) gowaku.Widget { return nil }})
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	tt.Settle()
	tt.Tap("Empty")
	sees(t, tt, "Empty has failed.", true)
	if !containing(tt, "a panel's Build returned no widget") {
		t.Fatalf("the reason is not shown\n%s", tt.Dump())
	}
	tt.Tap("Files")
	sees(t, tt, "Files shows ", true)
}

// Another record starts at its top, and the same one stays where it is.
func TestAnotherRecordStartsAtItsTop(t *testing.T) {
	var panel *workbench.Panel
	_, tt := open(t, workbench.Extension{Name: "Long", Start: func(l *workbench.Load) error {
		panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Long", Icon: icons.File(), Build: func(record string) gowaku.Widget {
			return basic.VStack(basic.Text{Content: "top of " + record}, basic.SizedBox{Height: 3000})
		}})
		return nil
	}})
	top := func(record string) float32 {
		t.Helper()
		panel.Open(record)
		tt.Settle()
		n, ok := tt.Find("top of " + record)
		if !ok {
			t.Fatal(tt.Dump())
		}
		return n.Rect.Y
	}
	start := top("A")
	title, _ := tt.FindRole(semantics.RoleHeading, "Long")
	below := title.Rect.Center()
	below.Y += 100
	tt.ScrollAt(below, 0, -100, 0)
	if y := top("A"); y >= start {
		t.Errorf("A went back to its top, %v", y)
	}
	if y := top("B"); y != start {
		t.Errorf("B starts at %v, want %v", y, start)
	}
}

// A press of a button whose input changed since it was drawn does nothing, whether or not
// it was drawn again in the meantime, and for a key as for the pointer.
func TestRevisionReplacedDuringPress(t *testing.T) {
	var revision uint64
	e, tt := newEditor(t, func(e *editor, _ string) gowaku.Widget {
		return e.panel.Button("Add", control.ButtonNormal, workbench.Request{
			Title: "Add", Target: "new", Do: e.does("add"), Revision: func() uint64 { return revision },
		})
	})
	for _, drawnAgain := range []bool{false, true} {
		tt.Press("Add")
		revision++
		if drawnAgain {
			e.panel.Open("")
			tt.Pump()
		}
		tt.Release()
		e.panel.Open("")
		tt.Settle()
	}
	for range 10 {
		if n, _ := tt.Find("Add"); n.State&semantics.Focused != 0 {
			break
		}
		tt.Key(input.KeyTab, 0)
	}
	for _, key := range []input.KeyCode{input.KeySpace, input.KeyEnter} {
		revision += 2 // changed and changed back
		tt.Key(key, 0)
		e.panel.Open("")
		tt.Settle()
	}
	sees(t, tt, "Requests", false)
	e.did(t)
	tt.Tap("Add")
	e.answers <- workbench.Result{Outcome: workbench.Accepted}
	answered(t, tt)
	e.did(t, "add")
}

// Extensions and panels whose names join to the same text keep their rows and settings apart.
func TestNamesThatJoinAlikeStayApart(t *testing.T) {
	panels := map[string]*workbench.Panel{}
	settings := map[string]*workbench.Setting[bool]{}
	extension := func(name, panel, title, shown string) workbench.Extension {
		return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
			settings[shown] = workbench.Declare(l, title, false)
			panels[shown] = l.Panel(workbench.PanelOptions{ID: panel, Title: shown, Icon: icons.File(),
				Build: func(string) gowaku.Widget { return basic.Text{Content: "body of " + shown} }})
			return nil
		}}
	}
	first, second := extension("a/b", "c", "c", "First"), extension("a", "b/c", "b/c", "Second")
	w, tt := open(t, first, second)
	tt.Tap("Settings")
	tt.Tap("c")
	panels["First"].Open("")
	panels["First"].Submit(workbench.Request{Title: "Ask first", Do: func(context.Context, string) workbench.Result {
		return workbench.Result{Outcome: workbench.Refused, Reason: "no"}
	}})
	tt.WaitUntil(func() bool { _, ok := tt.Find("refused: no"); return ok }, 0)
	w.Unload("a/b")
	w.Unload("a")
	for _, ext := range []workbench.Extension{first, second} {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	panels["Second"].Open("")
	tt.Settle()
	sees(t, tt, "body of Second", true)
	sees(t, tt, "Ask first", false)
	panels["First"].Open("")
	tt.Settle()
	sees(t, tt, "Ask first", true)
	sees(t, tt, "refused: no", true)
	if !settings["First"].Value() || settings["Second"].Value() {
		t.Fatalf("first is %v, second %v", settings["First"].Value(), settings["Second"].Value())
	}
}

// heldWork is a loading with a request and a Load.Go worker that wait to be let go.
type heldWork struct {
	load             *workbench.Load
	panel            *workbench.Panel
	cancelled        chan struct{}
	release          chan struct{}
	started, stopped atomic.Int32
}

func hold(t *testing.T) (*workbench.Workbench, *heldWork) {
	t.Helper()
	h := &heldWork{cancelled: make(chan struct{}, 2), release: make(chan struct{})}
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	err := w.Load(workbench.Extension{Name: "Held", Start: func(l *workbench.Load) error {
		h.load = l
		h.panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Held", Icon: icons.File(),
			Build: func(string) gowaku.Widget { return nil }})
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	h.panel.Open("")
	return w, h
}

func (h *heldWork) work(ctx context.Context) {
	h.started.Add(1)
	<-ctx.Done()
	h.cancelled <- struct{}{}
	<-h.release
	h.stopped.Add(1)
}

func (h *heldWork) submit() {
	h.panel.Submit(workbench.Request{Title: "Hold", Do: func(ctx context.Context, _ string) workbench.Result {
		h.work(ctx)
		return workbench.Result{Outcome: workbench.Unknown}
	}})
}

// A request or a worker is either counted and joined, or does not start.
func TestCloseJoinsWhatStartedAndStartsNothingElse(t *testing.T) {
	over, cancel := context.WithCancel(t.Context())
	cancel()
	t.Run("started before the close", func(t *testing.T) {
		w, h := hold(t)
		h.load.Go(h.work)
		h.submit()
		w.Close()
		for range 2 {
			<-h.cancelled
		}
		if err := workbench.Drain(over, w); !errors.Is(err, context.Canceled) {
			t.Fatalf("drained while two still run: %v", err)
		}
		close(h.release)
		if err := workbench.Drain(t.Context(), w); err != nil || h.stopped.Load() != 2 {
			t.Fatalf("%d returned, %v", h.stopped.Load(), err)
		}
	})
	t.Run("asked after the close", func(t *testing.T) {
		w, h := hold(t)
		w.Close()
		h.load.Go(h.work)
		h.submit()
		if err := workbench.Drain(t.Context(), w); err != nil || h.started.Load() != 0 {
			t.Fatalf("%d started, %v", h.started.Load(), err)
		}
	})
	t.Run("at the same time", func(t *testing.T) {
		w, h := hold(t)
		close(h.release)
		var asking sync.WaitGroup
		asking.Go(func() { h.load.Go(h.work) })
		w.Close()
		asking.Wait()
		if err := workbench.Drain(t.Context(), w); err != nil || h.started.Load() != h.stopped.Load() {
			t.Fatalf("%d started, %d returned, %v", h.started.Load(), h.stopped.Load(), err)
		}
	})
}

// What a loading owns is released once, whichever way it ends, and Drain says what failed.
func TestEveryLoadingIsReleasedOnce(t *testing.T) {
	released := map[string]int{}
	broken := errors.New("still held")
	extension := func(name string, start error, release error) workbench.Extension {
		return workbench.Extension{Name: name, Start: func(l *workbench.Load) error {
			workbench.OnEnd(l, func() error { released[name]++; return release })
			return start
		}}
	}
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	if w.Load(extension("failing", errors.New("no luck"), nil)) == nil {
		t.Fatal("Load hides the error")
	}
	for _, ext := range []workbench.Extension{extension("unloaded", nil, nil), extension("open", nil, broken)} {
		if err := w.Load(ext); err != nil {
			t.Fatal(err)
		}
	}
	w.Unload("unloaded")
	w.Unload("failing")
	w.Close()
	w.Close()
	if err := workbench.Drain(t.Context(), w); !errors.Is(err, broken) {
		t.Fatalf("Drain returns %v", err)
	}
	want := map[string]int{"failing": 1, "unloaded": 1, "open": 1}
	if !maps.Equal(released, want) {
		t.Fatalf("released %v, want %v", released, want)
	}
}

// Closing runs the window's queue until no loading waits, and refuses new requests.
func TestCloseWaitsForWhatALoadingStillSends(t *testing.T) {
	var sent []string
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	var panel *workbench.Panel
	answers := 0
	request := func(target string, state func(workbench.Result)) workbench.Request {
		return workbench.Request{Title: target, Target: target, State: state,
			Do: func(context.Context, string) workbench.Result { return workbench.Result{Outcome: workbench.Accepted} }}
	}
	var next func(workbench.Result)
	next = func(result workbench.Result) {
		if result.Outcome == workbench.Accepted {
			sent = append(sent, "answered")
			if answers++; answers == 1 {
				panel.SubmitAlways(request("second", next))
			}
		}
	}
	err := w.Load(workbench.Extension{Name: "Saving", Start: func(l *workbench.Load) error {
		panel = l.Panel(workbench.PanelOptions{ID: "main", Title: "Saving", Icon: icons.File(),
			Build: func(string) gowaku.Widget { return nil }})
		asked := false
		workbench.BeforeClose(l, func() bool {
			if !asked {
				asked = true
				panel.Submit(request("refused", func(r workbench.Result) { sent = append(sent, r.Reason) }))
				panel.SubmitAlways(request("first", next))
			}
			return answers < 2
		})
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	panel.Open("")
	w.Close()
	want := []string{"the window is closing", "answered", "answered"}
	if !slices.Equal(sent, want) {
		t.Fatalf("%q, want %q", sent, want)
	}
	if err := workbench.Drain(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}
