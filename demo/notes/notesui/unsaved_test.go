package notesui_test

import (
	"testing"

	"github.com/internetisalie/workbench"

	"github.com/bankai-tensei/gowaku/gowakutest"
)

// closed closes the workbench and returns what it then says is not saved.
func closed(t *testing.T, w *workbench.Workbench) string {
	t.Helper()
	w.Close()
	if err := workbench.Drain(t.Context(), w); err != nil {
		return err.Error()
	}
	return ""
}

// unsavedOfWork is what closing says of the texts of Work.
const unsavedOfWork = "release of \"Work\": not known to be saved:\n"

// Closing says each changed text that is not known to be saved, and nothing else.
func TestCloseSaysWhichChangedTextsAreNotSaved(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(*memory, *gowakutest.Tester)
		want string
	}{
		"saved": {do: func(_ *memory, tt *gowakutest.Tester) {
			replace(tt, "Text of NOTE-1", "tea")
			wait(tt, "NOTE-1 tea")
		}, want: ""},
		"refused": {do: func(m *memory, tt *gowakutest.Tester) {
			m.refuse = "no room"
			replace(tt, "Text of NOTE-1", "tea")
			wait(tt, "Save failed: no room")
		}, want: unsavedOfWork + `NOTE-1: "tea"`},
		"the answer lost": {do: func(m *memory, tt *gowakutest.Tester) {
			m.unsure = true
			replace(tt, "Text of NOTE-1", "tea")
			wait(tt, "Save uncertain")
		}, want: unsavedOfWork + `NOTE-1: "tea"`},
		"refused and dismissed": {do: func(m *memory, tt *gowakutest.Tester) {
			m.refuse = "no room"
			replace(tt, "Text of NOTE-1", "tea")
			wait(tt, "Save failed: no room")
			tt.Tap("Dismiss")
			wait(tt, "Unsaved")
		}, want: unsavedOfWork + `NOTE-1: "tea"`},
		"emptied after a save": {do: func(m *memory, tt *gowakutest.Tester) {
			stall(tt, m)
			replace(tt, "Text of NOTE-1", "tea")
			wait(tt, "Saved")
			replace(tt, "Text of NOTE-1", "")
		}, want: unsavedOfWork + `NOTE-1: ""`},
	} {
		t.Run(name, func(t *testing.T) {
			m := with("one")
			w, tt := show(t, m)
			open(t, w, tt, "NOTE-1")
			wait(tt, "NOTE-1 one")
			c.do(m, tt)
			if got := closed(t, w); got != c.want {
				t.Fatalf("closing said %q, want %q", got, c.want)
			}
		})
	}
}

// Closing says the notes in the order of their IDs, before any new note.
func TestCloseSaysEveryUnsavedTextInOrder(t *testing.T) {
	m := with("one", "two", "three")
	m.refuse = "no room"
	w, tt := show(t, m)
	for _, id := range []string{"NOTE-3", "NOTE-1", "NOTE-2"} {
		open(t, w, tt, id)
		replace(tt, "Text of "+id, "new "+id)
		wait(tt, "Save failed: no room")
	}
	open(t, w, tt, "") // without the editor, Add note is in view
	for _, text := range []string{"pears", "apples"} {
		replace(tt, "New note", text)
		tt.Tap("Add note")
		wait(tt, "Add “"+text+"”")
		lacks(tt, "waiting for an answer")
	}
	want := unsavedOfWork + "NOTE-1: \"new NOTE-1\"\nNOTE-2: \"new NOTE-2\"\nNOTE-3: \"new NOTE-3\"\n" +
		"a new note: \"apples\"\na new note: \"pears\""
	if got := closed(t, w); got != want {
		t.Fatalf("closing said %q, want %q", got, want)
	}
}

// Closing says each note sent with Add note whose answer was refused or never came.
func TestCloseSaysWhichNewNotesAreNotSaved(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(*memory, *gowakutest.Tester)
		want string
	}{
		"never added": {do: func(*memory, *gowakutest.Tester) {}, want: ""},
		"added": {do: func(_ *memory, tt *gowakutest.Tester) {
			tt.Tap("Add note")
			wait(tt, "NOTE-2 milk")
		}, want: ""},
		"refused": {do: func(m *memory, tt *gowakutest.Tester) {
			m.refuse = "no room"
			tt.Tap("Add note")
			wait(tt, "refused: no room")
		}, want: unsavedOfWork + `a new note: "milk"`},
		"the answer lost": {do: func(m *memory, tt *gowakutest.Tester) {
			m.unsure = true
			tt.Tap("Add note")
			wait(tt, "Ask again")
		}, want: unsavedOfWork + `a new note: "milk"`},
		"refused, then added": {do: func(m *memory, tt *gowakutest.Tester) {
			m.refuse = "no room"
			tt.Tap("Add note")
			wait(tt, "refused: no room")
			m.refuse = ""
			tt.Tap("Add note")
			wait(tt, "NOTE-2 milk")
		}, want: ""},
		"answered while closing": {do: func(m *memory, tt *gowakutest.Tester) {
			m.hold = make(chan struct{})
			tt.Tap("Add note")
			close(m.hold) // no frame is drawn, so only closing can take the answer
		}, want: ""},
	} {
		t.Run(name, func(t *testing.T) {
			m := with("one")
			w, tt := drafted(t, m, "milk")
			c.do(m, tt)
			if got := closed(t, w); got != c.want {
				t.Fatalf("closing said %q, want %q", got, c.want)
			}
		})
	}
}
