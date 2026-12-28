package notesui_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notesui"

	"github.com/bankai-tensei/gowaku/gowakutest"
	"github.com/bankai-tensei/gowaku/icons"
	"github.com/bankai-tensei/gowaku/input"
	"github.com/bankai-tensei/gowaku/semantics"
	"github.com/bankai-tensei/gowaku/widgets/basic"
	"github.com/bankai-tensei/gowaku/widgets/interact"
	"golang.org/x/image/font/gofont/goregular"
)

// memory is notes.Notes without a store.
type memory struct {
	mu       sync.Mutex
	list     notes.List
	changes  []notes.Change
	requests []notes.Request
	err      error         // instead of List and Changes
	hold     chan struct{} // if set, Write answers once it is closed
	unsure   bool          // Write stores the note, but does not say so
}

func (m *memory) List(context.Context) (notes.List, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.list, m.err
}

func (m *memory) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	for end := time.Now().Add(wait); ; time.Sleep(time.Millisecond) {
		m.mu.Lock()
		changes, err := slices.Clone(m.changes[after:]), m.err
		m.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if len(changes) > 0 || ctx.Err() != nil || time.Now().After(end) {
			return changes, nil
		}
	}
}

func (m *memory) Write(_ context.Context, r notes.Request) notes.Result {
	if m.hold != nil {
		<-m.hold
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, r)
	note := notes.Note{ID: r.ID, Text: r.Text}
	if note.ID == "" {
		note.ID = "NOTE-" + string(rune('1'+len(m.list.Notes)))
	}
	change := notes.Change{At: m.list.At + 1, Note: note}
	m.changes, m.list = append(m.changes, change), m.list.Apply(change)
	if m.unsure {
		return notes.Result{Outcome: notes.Unknown, Reason: "no answer"}
	}
	return notes.Result{Outcome: notes.Accepted, Note: note}
}

func (m *memory) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err = err
}

func (m *memory) written() []notes.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.requests)
}

func with(texts ...string) *memory {
	m := new(memory)
	for _, text := range texts {
		m.Write(context.Background(), notes.Request{Text: text})
	}
	m.requests = nil
	return m
}

func show(t *testing.T, service notes.Notes) (*workbench.Workbench, *gowakutest.Tester) {
	t.Helper()
	w := workbench.New(t.Context(), basic.Text{Content: "home"})
	t.Cleanup(w.Close)
	err := w.Load(notesui.New(notesui.Options{
		Instance: "Work", Notes: service, Icon: icons.Document(), Trouble: func() notesui.Trouble { return notesui.Trouble{} },
		Shortcut: interact.Shortcut{Key: input.Key1, Modifiers: input.ModControl}, Every: time.Millisecond,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return w, gowakutest.New(t, w.Window(), gowakutest.Options{Width: 1000, Height: 800, Fonts: [][]byte{goregular.TTF}})
}

func wait(tt *gowakutest.Tester, label string) {
	tt.WaitUntil(func() bool { _, ok := tt.Find(label); return ok }, 0)
}

func gone(t *testing.T, tt *gowakutest.Tester, label string) {
	t.Helper()
	if _, ok := tt.Find(label); ok {
		t.Fatalf("%q is shown\n%s", label, tt.Dump())
	}
}

func count(tt *gowakutest.Tester) string {
	n, ok := tt.FindRole(semantics.RoleButton, "Work")
	if !ok {
		return "no button"
	}
	return n.Value
}

func open(t *testing.T, w *workbench.Workbench, tt *gowakutest.Tester, record string) {
	t.Helper()
	if err := w.Open("Work", notesui.Panel, record); err != nil {
		t.Fatal(err)
	}
	tt.Settle()
}

func TestListCountAndAdd(t *testing.T) {
	m := with("one", "two")
	_, tt := show(t, m)
	tt.WaitUntil(func() bool { return count(tt) == "2" }, 0) // while the panel is closed
	tt.Key(input.Key1, input.ModControl)
	wait(tt, "NOTE-2 two")
	tt.Tap("New note")
	tt.Type("three")
	tt.Tap("Add note")
	wait(tt, "NOTE-3 three")
	gone(t, tt, "accepted")
	gone(t, tt, "Dismiss")
	if n, _ := tt.FindRole(semantics.RoleTextField, "New note"); n.Value != "" {
		t.Fatalf("the field still has %q", n.Value)
	}
	if r := m.written(); len(r) != 1 || r[0].Number == "" || r[0].ID != "" || r[0].Text != "three" {
		t.Fatalf("%+v", r)
	}
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}

	tt.Tap("Settings")
	tt.Tap("Newest note first")
	first, _ := tt.Find("NOTE-3 three")
	last, _ := tt.Find("NOTE-1 one")
	if first.Rect.Center().Y > last.Rect.Center().Y {
		t.Fatal("the setting has no effect")
	}
}

// Proof 3, with notes.
func TestNoteReplacedDuringPress(t *testing.T) {
	m := with("one", "two")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	tt.Tap("Text of NOTE-1")
	tt.Type("!")
	tt.Press("Save")
	open(t, w, tt, "NOTE-2")
	tt.Release()
	for range 20 {
		time.Sleep(time.Millisecond)
		tt.Pump()
	}
	if r := m.written(); len(r) != 0 {
		t.Fatalf("%+v", r)
	}
	tt.Tap("Save")
	wait(tt, "NOTE-2 two")
	tt.WaitUntil(func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }, 0)
	if r := m.written(); len(r) != 1 || r[0].ID != "NOTE-2" || r[0].Text != "two" {
		t.Fatalf("%+v", r)
	}
}

// Proof 4, with notes.
func TestPanelClosedBeforeTheAnswer(t *testing.T) {
	m := with()
	w, tt := show(t, m)
	m.hold = make(chan struct{})
	open(t, w, tt, "")
	tt.Tap("New note")
	tt.Type("late")
	tt.Tap("Add note")
	wait(tt, "waiting for an answer")
	tt.Tap("Close Work")
	close(m.hold)
	tt.WaitUntil(func() bool { return count(tt) == "1" }, 0)
	gone(t, tt, "Close Work")
	tt.Tap("Work")
	wait(tt, "accepted")
	wait(tt, "Add “late”")
	wait(tt, "NOTE-1 late")
}

func TestOldListIsMarkedAndNeverEmpty(t *testing.T) {
	m := with("one")
	m.fail(notes.ErrUnreachable)
	w, tt := show(t, m)
	open(t, w, tt, "")
	wait(tt, "The notes have not been read yet.")
	m.fail(nil)
	wait(tt, "NOTE-1 one")
	gone(t, tt, "This list may be old.")
	m.fail(notes.ErrUnreachable)
	wait(tt, "This list may be old.")
	wait(tt, "NOTE-1 one")
	m.Write(t.Context(), notes.Request{Text: "missed"})
	m.fail(nil)
	wait(tt, "NOTE-2 missed")
	tt.WaitUntil(func() bool { _, ok := tt.Find("This list may be old."); return !ok }, 0)
}

func TestLongTextsFit(t *testing.T) {
	_, tt := show(t, with(strings.Repeat("a long note ", 40)))
	tt.Tap("Work")
	tt.WaitUntil(func() bool { return count(tt) == "1" }, 0)
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}

func value(t *testing.T, tt *gowakutest.Tester, field string) string {
	t.Helper()
	n, ok := tt.FindRole(semantics.RoleTextField, field)
	if !ok {
		t.Fatalf("no field %q\n%s", field, tt.Dump())
	}
	return n.Value
}

// Once a text is saved, the field shows what the list has, also when somebody else changes it.
func TestFieldFollowsAfterSave(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	tt.Tap("Text of NOTE-1")
	tt.Type("!")
	mine := value(t, tt, "Text of NOTE-1")
	m.hold = make(chan struct{})
	tt.Tap("Save")
	close(m.hold)
	wait(tt, "NOTE-1 "+mine)
	tt.WaitUntil(func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }, 0)
	if v := value(t, tt, "Text of NOTE-1"); v != mine {
		t.Fatalf("the field shows %q", v)
	}
	m.Write(t.Context(), notes.Request{ID: "NOTE-1", Text: "theirs"})
	wait(tt, "NOTE-1 theirs")
	if v := value(t, tt, "Text of NOTE-1"); v != "theirs" {
		t.Fatalf("the field still shows %q", v)
	}
	tt.Tap("Text of NOTE-1")
	tt.Type("?")
	typed := value(t, tt, "Text of NOTE-1")
	m.Write(t.Context(), notes.Request{ID: "NOTE-1", Text: "again"})
	wait(tt, "NOTE-1 again")
	if v := value(t, tt, "Text of NOTE-1"); v != typed || !strings.Contains(v, "?") {
		t.Fatalf("what was being typed became %q", v)
	}
}

// The answer to a save leaves alone what was typed since.
func TestTypingGoesOnWhileSaving(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	tt.Tap("Text of NOTE-1")
	tt.Type("!")
	saved := value(t, tt, "Text of NOTE-1")
	m.hold = make(chan struct{})
	tt.Tap("Save")
	tt.Tap("Text of NOTE-1")
	tt.Type("?")
	typed := value(t, tt, "Text of NOTE-1")
	close(m.hold)
	wait(tt, "NOTE-1 "+saved)
	tt.WaitUntil(func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }, 0)
	if v := value(t, tt, "Text of NOTE-1"); v != typed || v == saved {
		t.Fatalf("%q became %q", typed, v)
	}
}

// Until the list has the saved text, the field must not fall back to the old one.
func TestFieldKeepsTheSavedTextUntilTheListHasIt(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	tt.Tap("Text of NOTE-1")
	tt.Type("!")
	mine := value(t, tt, "Text of NOTE-1")
	m.fail(notes.ErrUnreachable) // the list stays as it is
	wait(tt, "This list may be old.")
	tt.Tap("Save")
	tt.WaitUntil(func() bool { _, ok := tt.Find("waiting for an answer"); return !ok }, 0)
	wait(tt, "NOTE-1 one")
	if v := value(t, tt, "Text of NOTE-1"); v != mine {
		t.Fatalf("the field went back to %q", v)
	}
}

// An unknown outcome leaves nothing that would store the note a second time.
func TestUnknownAddClearsTheDraft(t *testing.T) {
	m := with()
	m.unsure = true
	w, tt := show(t, m)
	open(t, w, tt, "")
	tt.Tap("New note")
	tt.Type("maybe")
	tt.Tap("Add note")
	wait(tt, "Ask again")
	wait(tt, "Add “maybe”")
	if v := value(t, tt, "New note"); v != "" {
		t.Fatalf("the field still has %q", v)
	}
	tt.Tap("Add note")
	if r := m.written(); len(r) != 1 {
		t.Fatalf("%+v", r)
	}
}

// Saving a text that is longer than the window leaves its field and button in view.
func TestLongSaveLeavesFieldAndButtonInView(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "Text of NOTE-1")
	tt.Tap("Text of NOTE-1")
	tt.Type(strings.Repeat("a long note ", 100))
	long := value(t, tt, "Text of NOTE-1")
	tt.Tap("Save")
	wait(tt, "NOTE-1 "+long)
	field, ok := tt.FindRole(semantics.RoleTextField, "Text of NOTE-1")
	if !ok {
		t.Fatal(tt.Dump())
	}
	save, ok := tt.FindRole(semantics.RoleButton, "Save")
	if !ok {
		t.Fatal(tt.Dump())
	}
	if field.Rect.Y < 0 || field.Rect.Y+field.Rect.H > 760 || save.Rect.Y < 0 || save.Rect.Y+save.Rect.H > 760 {
		t.Fatalf("field at %v, button at %v", field.Rect, save.Rect)
	}
}

// Another long note starts at its top in the editor, not where the first one was scrolled.
func TestAnotherLongNoteStartsAtItsTop(t *testing.T) {
	one := "one starts here " + strings.Repeat("a long note ", 400)
	two := "two starts here " + strings.Repeat("b long note ", 400)
	m := with(one, two)
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "Text of NOTE-1")
	top := func(prefix string) float32 {
		t.Helper()
		var x, y float32 = -1, -1
		for _, n := range tt.FindAllFunc(func(n *gowakutest.Node) bool {
			return n.Role == semantics.RoleText && strings.HasPrefix(n.Label, prefix)
		}) {
			if x < 0 || n.Rect.X < x {
				x, y = n.Rect.X, n.Rect.Y
			}
		}
		if x < 0 {
			t.Fatal(tt.Dump())
		}
		return y
	}
	start := top("one starts here")
	field, _ := tt.FindRole(semantics.RoleTextField, "Text of NOTE-1")
	point := field.Rect.Center()
	point.Y = field.Rect.Y - 100
	tt.ScrollAt(point, 0, -500, 0)
	if y := top("one starts here"); y >= start {
		t.Fatalf("the text did not scroll: %v, was %v", y, start)
	}
	open(t, w, tt, "NOTE-2")
	wait(tt, "Text of NOTE-2")
	if y := top("two starts here"); y != start {
		t.Fatalf("NOTE-2 starts at %v, want %v", y, start)
	}
}

// A note that is longer than the window leaves its field and the form in reach.
func TestLongNoteLeavesTheFormInReach(t *testing.T) {
	m := with(strings.Repeat("a long note ", 400))
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "Text of NOTE-1")
	heading, _ := tt.FindRole(semantics.RoleHeading, "Work")
	low := heading.Rect.Center()
	low.Y += 500
	tt.ScrollAt(low, 0, -500, 0)
	tt.Tap("Text of NOTE-1")
	tt.Tap("Save")
	tt.Tap("New note")
	tt.Type("short")
	tt.Tap("Add note")
	wait(tt, "NOTE-2 short")
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}
