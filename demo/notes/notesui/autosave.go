package notesui

import (
	"slices"

	"github.com/internetisalie/workbench"
	"github.com/internetisalie/workbench/demo/notes"
)

// autosave holds what the user made of the texts of notes, until the list has them. It sends
// one save of the notebook at a time, and belongs to the window's goroutine.
type autosave struct {
	edits   map[string]*edit  // by note ID: the notes that have a text of their own
	saved   map[string]string // by note ID: the text last saved, once the field follows the list
	waiting []string          // the notes whose text is to be sent, in the order they began to wait
	sent    int               // numbers each save
	closing bool              // the window is closing
}

// edit is the text of a note as the user left it, and how its latest save stands.
type edit struct {
	text string
	save int // the number of the latest save, or 0
	// result is that of the latest save: Waiting, an answer, or empty once the user has
	// dismissed its row.
	result workbench.Result
}

func (a *autosave) change(id, text string) {
	e := a.edits[id]
	if e == nil {
		e = &edit{}
		a.edits[id] = e
	}
	e.text = text
	if !slices.Contains(a.waiting, id) {
		a.waiting = append(a.waiting, id)
	}
}

// next returns the note whose text is to be sent now. A text that no supplier would take
// stays, and so does one whose latest save is uncertain, until the window closes.
func (a *autosave) next() (string, bool) {
	if a.unanswered() {
		return "", false
	}
	for _, id := range a.waiting {
		e := a.edits[id]
		if check(id, e.text) == nil && (a.closing || e.result.Outcome != workbench.Unknown) {
			return id, true
		}
	}
	return "", false
}

func (a *autosave) unanswered() bool {
	for _, e := range a.edits {
		if e.result.Outcome == workbench.Waiting {
			return true
		}
	}
	return false
}

// isSaved reports whether the text that the note id has of its own is known to be saved.
func (a *autosave) isSaved(id string) bool {
	return a.edits[id].result.Outcome == workbench.Accepted && !slices.Contains(a.waiting, id)
}

// listRead lets the fields of the notes that are saved follow the list again.
func (a *autosave) listRead() {
	for id, e := range a.edits {
		if a.isSaved(id) {
			a.saved[id] = e.text
			delete(a.edits, id)
		}
	}
}

// status says how the text of a note of the list stands, or nothing if it was not saved here.
func (a *autosave) status(note notes.Note) string {
	e := a.edits[note.ID]
	if e == nil {
		if text, ok := a.saved[note.ID]; ok && text == note.Text {
			return "Saved"
		}
		return ""
	}
	waits := slices.Contains(a.waiting, note.ID)
	invalid := check(note.ID, e.text)
	switch {
	case e.result.Outcome == workbench.Unknown:
		return "Save uncertain"
	case waits && invalid != nil:
		return "Save failed: " + invalid.Error()
	case !waits && e.result.Outcome == workbench.Refused:
		return "Save failed: " + e.result.Reason
	case waits || e.result.Outcome == workbench.Waiting:
		return "Saving…"
	case e.result.Outcome == workbench.Accepted:
		return "Saved"
	}
	return "Unsaved"
}

// check says what every supplier would refuse in a save.
func check(id, text string) error {
	return notes.Request{Number: "0", ID: id, Text: text}.Check()
}

// send saves the next text that waits.
func (x *extension) send() {
	id, ok := x.saves.next()
	if !ok {
		return
	}
	x.saves.sent++
	save := x.saves.sent
	e := x.saves.edits[id]
	e.save = save
	x.saves.waiting = slices.DeleteFunc(x.saves.waiting, func(other string) bool { return other == id })
	r := x.write(id, e.text)
	r.Target = id
	r.State = func(result workbench.Result) { // also with the panel closed
		if e := x.saves.edits[id]; e != nil && e.save == save {
			e.result = result
		}
		x.send()
	}
	// It does not go out only once the loading has stopped, and then nothing is left to keep.
	x.panel.SubmitAlways(r)
}

// beforeClose sends what waits, and reports whether a save or a new note has no answer yet.
func (x *extension) beforeClose() bool {
	if !x.saves.closing {
		x.saves.closing = true
		x.send()
	}
	return x.saves.unanswered() || x.adding.unanswered()
}
