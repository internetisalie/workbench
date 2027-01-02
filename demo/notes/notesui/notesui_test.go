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

	"github.com/bankai-tensei/gowaku/core"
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
	requests []notes.Request // what was stored
	asked    []notes.Request // every call of Write, in order
	busy     int             // calls of Write that have not returned
	most     int             // the most there ever were at once
	err      error           // instead of List and Changes
	hold     chan struct{}   // if set, each Write waits for a value, or for its closing
	unsure   bool            // Write stores the note, but does not say so
	refuse   string          // Write stores nothing, and gives this reason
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
	m.begin(r)
	defer m.end()
	if m.hold != nil {
		<-m.hold
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refuse != "" {
		return notes.Result{Outcome: notes.Refused, Reason: m.refuse}
	}
	note := notes.Note{ID: r.ID, Text: r.Text}
	if note.ID == "" {
		note.ID = "NOTE-" + string(rune('1'+len(m.list.Notes)))
	}
	if r.Number == "" || !slices.ContainsFunc(m.requests, func(o notes.Request) bool { return o.Number == r.Number }) {
		m.requests = append(m.requests, r)
		m.store(note)
	}
	if m.unsure {
		return notes.Result{Outcome: notes.Unknown, Reason: "no answer"}
	}
	return notes.Result{Outcome: notes.Accepted, Note: note}
}

func (m *memory) begin(r notes.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked = append(m.asked, r)
	m.busy++
	m.most = max(m.most, m.busy)
}

func (m *memory) end() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.busy--
}

// store adds a change; m.mu is held.
func (m *memory) store(note notes.Note) {
	change := notes.Change{At: m.list.At + 1, Note: note}
	m.changes, m.list = append(m.changes, change), m.list.Apply(change)
}

// publish changes a note as somebody else does, past hold and refuse.
func (m *memory) publish(id, text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.store(notes.Note{ID: id, Text: text})
}

func (m *memory) calls() []notes.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.asked)
}

// texts are the ID and text of each request.
func texts(requests []notes.Request) []string {
	var all []string
	for _, r := range requests {
		all = append(all, r.ID+" "+r.Text)
	}
	return all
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
	m.requests, m.asked, m.most = nil, nil, 0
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

// typeIn types text at the end of the field of the note that is shown.
func typeIn(tt *gowakutest.Tester, field, text string) {
	tt.Tap(field)
	tt.Key(input.KeyEnd, input.ModControl)
	tt.Type(text)
}

// replace types text in place of all that the field has.
func replace(tt *gowakutest.Tester, field, text string) {
	tt.Tap(field)
	tt.Key(input.KeyA, input.ModControl)
	if text == "" {
		tt.Key(input.KeyBackspace, 0)
		return
	}
	tt.Type(text)
}

// called waits until m was asked n times to write. A call posts nothing to the window, so
// WaitUntil alone can miss it until its time is up.
func called(tt *gowakutest.Tester, m *memory, n int) {
	for end := time.Now().Add(10 * time.Second); len(m.calls()) != n && time.Now().Before(end); {
		tt.Pump() // the window sends the next save once it has the answer to the last
		time.Sleep(time.Millisecond)
	}
	tt.WaitUntil(func() bool { return len(m.calls()) == n }, time.Nanosecond) // fails the test if not
}

func lacks(tt *gowakutest.Tester, label string) {
	tt.WaitUntil(func() bool { _, ok := tt.Find(label); return !ok }, 0)
}

// stall lets no list be read, so that what is saved stays the field's own text.
func stall(tt *gowakutest.Tester, m *memory) {
	m.fail(notes.ErrUnreachable)
	wait(tt, "This list may be old.")
}

// Each text is saved as the note's own, whichever note is shown when the save goes out.
func TestNoteReplacedDuringPress(t *testing.T) {
	m := with("one", "two")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	typeIn(tt, "Text of NOTE-1", "!")
	open(t, w, tt, "NOTE-2")
	typeIn(tt, "Text of NOTE-2", "!")
	tt.WaitUntil(func() bool { return len(m.written()) == 2 }, 0)
	if got, want := texts(m.written()), []string{"NOTE-1 one!", "NOTE-2 two!"}; !slices.Equal(got, want) {
		t.Fatalf("written %q, want %q", got, want)
	}
}

func TestAutosaveSendsOneTextAtATime(t *testing.T) {
	m := with("one", "two")
	w, tt := show(t, m)
	m.hold = make(chan struct{})
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	typeIn(tt, "Text of NOTE-1", "A")
	called(tt, m, 1)
	typeIn(tt, "Text of NOTE-1", "B")
	tt.Type("C")
	open(t, w, tt, "NOTE-2")
	typeIn(tt, "Text of NOTE-2", "X")
	open(t, w, tt, "NOTE-1")
	typeIn(tt, "Text of NOTE-1", "D")
	tt.Tap("Close Work")
	for n := 2; n <= 3; n++ {
		m.hold <- struct{}{}
		called(tt, m, n)
	}
	m.hold <- struct{}{}
	tt.WaitUntil(func() bool { return len(m.written()) == 3 }, 0)
	written := m.written()
	if got, want := texts(written), []string{"NOTE-1 oneA", "NOTE-1 oneABCD", "NOTE-2 twoX"}; !slices.Equal(got, want) {
		t.Fatalf("written %q, want %q", got, want)
	}
	if n := written; n[0].Number == n[1].Number || n[1].Number == n[2].Number || n[0].Number == n[2].Number || m.most != 1 {
		t.Fatalf("%d at once, numbers %+v", m.most, written)
	}
}

func TestAutosaveKeepsATextThatNoStoreTakes(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "")
	wait(tt, "Save failed: a request needs a number and a text")
	if calls := m.calls(); len(calls) != 0 {
		t.Fatalf("sent %+v", calls)
	}
	tt.Type("new")
	wait(tt, "NOTE-1 new")
	if got, want := texts(m.written()), []string{"NOTE-1 new"}; !slices.Equal(got, want) {
		t.Fatalf("written %q, want %q", got, want)
	}
}

func TestFieldShowsTheTextUntilTheListHasIt(t *testing.T) {
	edited := func(t *testing.T, prepare func(*memory)) (*memory, *gowakutest.Tester) {
		m := with("one", "two")
		w, tt := show(t, m)
		open(t, w, tt, "NOTE-1")
		wait(tt, "NOTE-1 one")
		prepare(m)
		replace(tt, "Text of NOTE-1", "mine")
		return m, tt
	}
	field := func(t *testing.T, tt *gowakutest.Tester, want string) {
		t.Helper()
		if v := value(t, tt, "Text of NOTE-1"); v != want {
			t.Fatalf("the field shows %q, want %q", v, want)
		}
	}
	t.Run("accepted", func(t *testing.T) {
		m, tt := edited(t, func(m *memory) { m.hold = make(chan struct{}) })
		wait(tt, "Saving…")
		m.publish("NOTE-2", "other")
		wait(tt, "NOTE-2 other")
		field(t, tt, "mine")
		stall(tt, m)
		close(m.hold)
		wait(tt, "Saved")
		field(t, tt, "mine")
		m.fail(nil)
		wait(tt, "NOTE-1 mine")
		m.publish("NOTE-2", "later")
		wait(tt, "NOTE-2 later")
		if _, ok := tt.Find("Saved"); !ok {
			t.Fatalf("the saved note does not say so after a later list\n%s", tt.Dump())
		}
		field(t, tt, "mine")
		m.publish("NOTE-1", "theirs")
		wait(tt, "NOTE-1 theirs")
		field(t, tt, "theirs")
		gone(t, tt, "Saved")
	})
	t.Run("refused", func(t *testing.T) {
		m, tt := edited(t, func(m *memory) { m.refuse = "no room" })
		wait(tt, "Save failed: no room")
		m.publish("NOTE-2", "other")
		wait(tt, "NOTE-2 other")
		field(t, tt, "mine")
		if calls := m.calls(); len(calls) != 1 {
			t.Fatalf("sent %+v", calls)
		}
		typeIn(tt, "Text of NOTE-1", "!")
		called(tt, m, 2)
	})
	t.Run("unknown", func(t *testing.T) {
		m, tt := edited(t, func(m *memory) { m.unsure = true })
		wait(tt, "Save uncertain")
		field(t, tt, "mine")
		tt.Tap("Dismiss")
		wait(tt, "Unsaved")
		field(t, tt, "mine")
		if calls := m.calls(); len(calls) != 1 {
			t.Fatalf("sent %+v", calls)
		}
	})
}

func TestLostSaveIsAskedAgainOnlyOnRequest(t *testing.T) {
	m := with("one")
	m.unsure = true
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "tea")
	wait(tt, "Save uncertain")
	m.unsure = false
	replace(tt, "Text of NOTE-1", "milk")
	m.publish("NOTE-1", "tea")
	wait(tt, "NOTE-1 tea")
	if calls := m.calls(); len(calls) != 1 {
		t.Fatalf("sent %+v by itself", calls)
	}
	m.refuse = "no room"
	tt.Tap("Ask again")
	called(tt, m, 2)
	wait(tt, "Ask again")
	wait(tt, "Save uncertain")
	m.refuse, m.hold = "", make(chan struct{})
	again, _ := tt.Find("Ask again")
	for _, kind := range []core.PointerKind{core.PointerDown, core.PointerUp, core.PointerDown, core.PointerUp} { // with no frame between
		tt.Tree().DispatchPointer(core.PointerEvent{Kind: kind, Pos: again.Rect.Center(), Button: input.ButtonPrimary})
	}
	called(tt, m, 3)
	m.hold <- struct{}{}
	called(tt, m, 4)
	m.hold <- struct{}{}
	lacks(tt, "Saving…")
	lacks(tt, "Save uncertain")
	calls := m.calls()
	if got, want := texts(calls), []string{"NOTE-1 tea", "NOTE-1 tea", "NOTE-1 tea", "NOTE-1 milk"}; !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
	if calls[1].Number != calls[0].Number || calls[2].Number != calls[0].Number || calls[3].Number == calls[0].Number {
		t.Fatalf("numbers %+v", calls)
	}
}

// Closing sends the text that waits behind an uncertain save, which the open window holds back.
func TestCloseSendsTheTextBehindAnUncertainSave(t *testing.T) {
	m := with("one")
	m.unsure = true
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "tea")
	wait(tt, "Save uncertain")
	replace(tt, "Text of NOTE-1", "milk")
	if got, want := closed(t, w), unsavedOfWork+`NOTE-1: "milk"`; got != want {
		t.Fatalf("closing said %q, want %q", got, want)
	}
	if got, want := texts(m.calls()), []string{"NOTE-1 tea", "NOTE-1 milk"}; !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// A field that is emptied after a save stays empty when the list has the saved text.
func TestEmptiedFieldStaysWhenTheListHasTheSavedText(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	stall(tt, m)
	replace(tt, "Text of NOTE-1", "mine")
	wait(tt, "Saved")
	replace(tt, "Text of NOTE-1", "")
	m.fail(nil)
	wait(tt, "NOTE-1 mine")
	if v := value(t, tt, "Text of NOTE-1"); v != "" {
		t.Fatalf("the field went back to %q", v)
	}
}

// ahead accepts a write that no list has yet.
type ahead struct{ *memory }

func (ahead) Write(context.Context, notes.Request) notes.Result {
	return notes.Result{Outcome: notes.Accepted}
}

// A list that could not be read says nothing of the saved text, so the field keeps it.
func TestFieldKeepsTheSavedTextWhenTheListFails(t *testing.T) {
	m := with("one")
	w, tt := show(t, ahead{memory: m})
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "mine")
	wait(tt, "Saved")
	stall(tt, m)
	if v := value(t, tt, "Text of NOTE-1"); v != "mine" {
		t.Fatalf("the field went back to %q", v)
	}
}

// A list from before a save says nothing of it, and the one that has the saved text says Saved.
func TestSavedShowsOnceTheListHasTheText(t *testing.T) {
	m := with("one", "two")
	w, tt := show(t, ahead{memory: m})
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "mine")
	wait(tt, "Saved")
	m.publish("NOTE-2", "other")
	wait(tt, "NOTE-2 other")
	gone(t, tt, "Saved")
	m.publish("NOTE-1", "mine")
	wait(tt, "NOTE-1 mine")
	wait(tt, "Saved")
}

// Dismissing the row of an older save does not let another one out beside the latest.
func TestDismissOfAnOlderSaveLeavesTheLatestWaiting(t *testing.T) {
	m := with("one", "two")
	m.refuse = "no room"
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	replace(tt, "Text of NOTE-1", "a")
	wait(tt, "Save failed: no room")
	m.refuse, m.hold = "", make(chan struct{})
	replace(tt, "Text of NOTE-1", "b")
	called(tt, m, 2)
	tt.Tap("Dismiss")
	open(t, w, tt, "NOTE-2")
	replace(tt, "Text of NOTE-2", "c")
	waiting := len(tt.FindAll("waiting for an answer"))
	close(m.hold) // also if the test fails, since closing the window waits for the saves
	called(tt, m, 3)
	if waiting != 1 {
		t.Fatalf("%d saves waited at once", waiting)
	}
	if got, want := texts(m.calls()), []string{"NOTE-1 a", "NOTE-1 b", "NOTE-2 c"}; !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// drafted returns a panel with a draft of a new note, and the keyboard on Add note.
func drafted(t *testing.T, m *memory, draft string) (*workbench.Workbench, *gowakutest.Tester) {
	t.Helper()
	w, tt := show(t, m)
	open(t, w, tt, "")
	tt.Tap("New note")
	tt.Type(draft)
	tt.Key(input.KeyTab, 0)
	if n, _ := tt.Find("Add note"); n.State&semantics.Focused == 0 {
		t.Fatalf("Add note does not have the keyboard\n%s", tt.Dump())
	}
	return w, tt
}

// Neither a press by pointer nor one by key adds a draft that changed since it was drawn.
func TestAddOfAChangedDraftDoesNothing(t *testing.T) {
	// inField changes the draft from the button and comes back, with no frame drawn.
	inField := func(tt *gowakutest.Tester, change func()) {
		tt.Tree().DispatchKey(core.KeyEvent{Key: input.KeyTab, Modifiers: input.ModShift})
		change()
		tt.Tree().DispatchKey(core.KeyEvent{Key: input.KeyTab})
	}
	changes := map[string]struct {
		change func(*gowakutest.Tester)
		want   string
	}{
		"changed": {func(tt *gowakutest.Tester) { tt.Tree().DispatchText("b") }, "ab"},
		"changed back": {func(tt *gowakutest.Tester) {
			tt.Tree().DispatchText("b")
			tt.Tree().DispatchKey(core.KeyEvent{Key: input.KeyBackspace})
		}, "a"},
	}
	for name, c := range changes {
		t.Run("pointer, "+name, func(t *testing.T) {
			m := with()
			_, tt := drafted(t, m, "a")
			button, _ := tt.Find("Add note")
			at := button.Rect.Center()
			tt.Tree().DispatchPointer(core.PointerEvent{Kind: core.PointerDown, Pos: at, Button: input.ButtonPrimary})
			inField(tt, func() { c.change(tt) })
			tt.Tree().DispatchPointer(core.PointerEvent{Kind: core.PointerUp, Pos: at, Button: input.ButtonPrimary})
			tt.Pump()
			tt.Settle()
			nothing(t, tt, m, c.want)
		})
		t.Run("key, "+name, func(t *testing.T) {
			m := with()
			_, tt := drafted(t, m, "a")
			inField(tt, func() { c.change(tt) })
			tt.Tree().DispatchKey(core.KeyEvent{Key: input.KeySpace})
			tt.Pump()
			tt.Settle()
			nothing(t, tt, m, c.want)
		})
	}
}

// nothing fails if the draft is not as the change left it, or Add note wrote or left a row.
func nothing(t *testing.T, tt *gowakutest.Tester, m *memory, draft string) {
	t.Helper()
	if v := value(t, tt, "New note"); v != draft {
		t.Fatalf("the draft is %q, want %q", v, draft)
	}
	gone(t, tt, "Requests")
	if calls := m.calls(); len(calls) != 0 {
		t.Fatalf("sent %+v", calls)
	}
}

func TestAddPressedTwiceWritesOnce(t *testing.T) {
	m := with()
	m.hold = make(chan struct{})
	_, tt := drafted(t, m, "a")
	button, _ := tt.Find("Add note")
	for _, kind := range []core.PointerKind{core.PointerDown, core.PointerUp, core.PointerDown, core.PointerUp} { // with no frame between
		tt.Tree().DispatchPointer(core.PointerEvent{Kind: kind, Pos: button.Rect.Center(), Button: input.ButtonPrimary})
	}
	tt.Settle()
	close(m.hold)
	wait(tt, "NOTE-1 a")
	tt.Tap("Add note")
	if got, want := texts(m.calls()), []string{" a"}; !slices.Equal(got, want) {
		t.Fatalf("asked %q, want %q", got, want)
	}
}

// The answer to Add note leaves a draft alone that was changed while it was on its way.
func TestAnswerLeavesADraftThatWasChangedMeanwhile(t *testing.T) {
	m := with()
	m.hold = make(chan struct{})
	_, tt := drafted(t, m, "a")
	tt.Tap("Add note")
	called(tt, m, 1)
	typeIn(tt, "New note", "b")
	close(m.hold)
	lacks(tt, "waiting for an answer")
	if v := value(t, tt, "New note"); v != "ab" {
		t.Fatalf("the draft is %q, want %q", v, "ab")
	}
}

// The answer to Add note that no opening showed stays, and the draft is cleared all the same.
func TestPanelClosedBeforeTheAnswer(t *testing.T) {
	for _, reopened := range []bool{false, true} {
		name := "answered while closed"
		if reopened {
			name = "answered after reopening"
		}
		t.Run(name, func(t *testing.T) {
			m := with()
			w, tt := show(t, m)
			m.hold = make(chan struct{})
			open(t, w, tt, "")
			tt.Tap("New note")
			tt.Type("late")
			tt.Tap("Add note")
			wait(tt, "waiting for an answer")
			tt.Tap("Close Work")
			if reopened {
				tt.Tap("Work")
				if v := value(t, tt, "New note"); v != "late" {
					t.Fatalf("the draft is %q", v)
				}
			}
			close(m.hold)
			tt.WaitUntil(func() bool { return count(tt) == "1" }, 0)
			if !reopened {
				gone(t, tt, "Close Work")
				tt.Tap("Work")
			}
			wait(tt, "accepted")
			wait(tt, "Add “late”")
			wait(tt, "NOTE-1 late")
			if v := value(t, tt, "New note"); v != "" {
				t.Fatalf("the draft is %q", v)
			}
			tt.Tap("Close Work")
			tt.Tap("Work")
			tt.Tap("Dismiss")
			gone(t, tt, "accepted")
		})
	}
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
	typeIn(tt, "Text of NOTE-1", "!")
	wait(tt, "NOTE-1 one!")
	lacks(tt, "Saving…")
	if v := value(t, tt, "Text of NOTE-1"); v != "one!" {
		t.Fatalf("the field shows %q", v)
	}
	m.publish("NOTE-1", "theirs")
	wait(tt, "NOTE-1 theirs")
	if v := value(t, tt, "Text of NOTE-1"); v != "theirs" {
		t.Fatalf("the field still shows %q", v)
	}
	m.hold = make(chan struct{})
	typeIn(tt, "Text of NOTE-1", "?")
	m.publish("NOTE-1", "again")
	wait(tt, "NOTE-1 again")
	if v := value(t, tt, "Text of NOTE-1"); v != "theirs?" {
		t.Fatalf("what was being typed became %q", v)
	}
	close(m.hold)
}

// The answer to a save leaves alone what was typed since.
func TestTypingGoesOnWhileSaving(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	m.hold = make(chan struct{})
	typeIn(tt, "Text of NOTE-1", "!")
	typeIn(tt, "Text of NOTE-1", "?")
	m.hold <- struct{}{}
	wait(tt, "NOTE-1 one!")
	if v := value(t, tt, "Text of NOTE-1"); v != "one!?" {
		t.Fatalf("the field shows %q", v)
	}
	m.hold <- struct{}{}
	wait(tt, "NOTE-1 one!?")
	if got, want := texts(m.written()), []string{"NOTE-1 one!", "NOTE-1 one!?"}; !slices.Equal(got, want) {
		t.Fatalf("written %q, want %q", got, want)
	}
}

// Until the list has the saved text, the field must not fall back to the old one.
func TestFieldKeepsTheSavedTextUntilTheListHasIt(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "NOTE-1 one")
	m.fail(notes.ErrUnreachable) // the list stays as it is
	wait(tt, "This list may be old.")
	typeIn(tt, "Text of NOTE-1", "!")
	wait(tt, "Saved")
	wait(tt, "NOTE-1 one")
	if v := value(t, tt, "Text of NOTE-1"); v != "one!" {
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

// Saving a text that is longer than the window leaves its field and status in view.
func TestLongSaveLeavesFieldAndStatusInView(t *testing.T) {
	m := with("one")
	w, tt := show(t, m)
	open(t, w, tt, "NOTE-1")
	wait(tt, "Text of NOTE-1")
	stall(tt, m)
	typeIn(tt, "Text of NOTE-1", strings.Repeat("a long note ", 100))
	wait(tt, "Saved")
	field, ok := tt.FindRole(semantics.RoleTextField, "Text of NOTE-1")
	if !ok {
		t.Fatal(tt.Dump())
	}
	status, _ := tt.Find("Saved")
	if field.Rect.Y < 0 || field.Rect.Y+field.Rect.H > 760 || status.Rect.Y < 0 || status.Rect.Y+status.Rect.H > 760 {
		t.Fatalf("field at %v, status at %v", field.Rect, status.Rect)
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
	typeIn(tt, "Text of NOTE-1", "!")
	tt.Tap("New note")
	tt.Type("short")
	tt.Tap("Add note")
	wait(tt, "NOTE-2 short")
	for _, warning := range tt.Warnings() {
		t.Error(warning)
	}
}
