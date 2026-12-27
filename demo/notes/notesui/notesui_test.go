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
		if err != nil || len(changes) > 0 || ctx.Err() != nil || time.Now().After(end) {
			return changes, err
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
