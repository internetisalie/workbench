// Package supply has the two ways to provide the demo's notes, as components of the
// product: from a file in this process, or from a server.
package supply

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

// InFile is the row of an instance that keeps its notes in the file at path.
func InFile(instance, path, why string) Row {
	return Row{Instance: instance, Module: inject.NewModule("notes-file",
		inject.Provide[*journal](func(health *observe.Health) *journal {
			return &journal{path: path, health: health}
		}),
		inject.Provide[notes.Notes](newBook, inject.Note(cmp.Or(why, "notes in this process"))),
		inject.Offers[notes.Notes](),
	)}
}

// entry is a request that was carried out, with the note it led to. Requests are kept so
// that a number is still known after a restart.
type entry struct {
	Request notes.Request `json:"request"`
	Note    notes.Note    `json:"note"`
}

// journal is a file with one entry a line. Entries are only ever added.
type journal struct {
	path    string
	health  *observe.Health
	file    *os.File
	entries []entry
	failed  error
}

// Startup reads the file. An entry was acknowledged only after its line was complete, so
// an incomplete last line is dropped.
func (j *journal) Startup() (err error) {
	file, err := os.OpenFile(j.path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	j.file = file
	defer func() {
		if err != nil {
			err = errors.Join(err, j.file.Close())
			j.file = nil
		}
	}()
	var end int64
	for lines := bufio.NewReader(j.file); ; {
		line, readErr := lines.ReadBytes('\n')
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
		var e entry
		if err = json.Unmarshal(line, &e); err != nil {
			return fmt.Errorf("%s, line %d: %w", j.path, len(j.entries)+1, err)
		}
		j.entries = append(j.entries, e)
		end += int64(len(line))
	}
	if err = j.file.Truncate(end); err != nil {
		return err
	}
	_, err = j.file.Seek(end, io.SeekStart)
	return err
}

func (j *journal) Shutdown() error {
	if j.file == nil {
		return nil
	}
	return j.file.Close()
}

// add writes an entry. Once that has failed, the end of the file is in doubt and nothing
// more may be written.
func (j *journal) add(e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err = j.file.Write(append(line, '\n')); err == nil {
		err = j.file.Sync()
	}
	if err != nil {
		j.failed = err
		j.health.Report(observe.Failed, err.Error())
		return err
	}
	j.entries = append(j.entries, e)
	return nil
}

// maxChanges is how far back Changes goes. Reading the list again is cheaper then.
const maxChanges = 100

// book is notes.Notes on top of a journal. The position is the number of entries.
type book struct {
	meter *observe.Meter

	mu      sync.Mutex
	journal *journal
	list    notes.List
	numbers map[string]int // index of the entry
	changed chan struct{}  // closed at the next change
}

func newBook(j *journal, meter *observe.Meter) notes.Notes {
	return &book{journal: j, meter: meter, numbers: map[string]int{}, changed: make(chan struct{})}
}

// Startup runs after that of the journal, which has read the file by then. In the
// constructor it has not.
func (b *book) Startup() error {
	for i := range b.journal.entries {
		b.follow(i)
	}
	return nil
}

// follow brings the list up to date with entry i.
func (b *book) follow(i int) {
	e := b.journal.entries[i]
	b.numbers[e.Request.Number] = i
	b.list = b.list.Apply(notes.Change{At: notes.Position(i + 1), Note: e.Note})
}

func (b *book) List(context.Context) (notes.List, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.list, nil // Apply never changes a list that was handed out
}

func (b *book) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		changes, changed, err := b.since(after)
		if err != nil || len(changes) > 0 || wait <= 0 {
			return changes, err
		}
		select {
		case <-changed:
		case <-timer.C:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (b *book) since(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// A position ahead of this store belongs to another one.
	if after > b.list.At || b.list.At-after > maxChanges || after < 0 {
		return nil, nil, notes.ErrTooOld
	}
	var changes []notes.Change
	for i := after; i < b.list.At; i++ {
		changes = append(changes, notes.Change{At: i + 1, Note: b.journal.entries[i].Note})
	}
	return changes, b.changed, nil
}

func (b *book) Write(ctx context.Context, r notes.Request) notes.Result {
	refused := func(reason string) notes.Result { return notes.Result{Outcome: notes.Refused, Reason: reason} }
	if err := r.Check(); err != nil {
		return refused(err.Error())
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if i, ok := b.numbers[r.Number]; ok {
		if e := b.journal.entries[i]; e.Request == r {
			return notes.Result{Outcome: notes.Accepted, Note: e.Note}
		}
		return refused("another request had this number")
	}
	note := notes.Note{ID: r.ID, Text: r.Text}
	switch exists := b.has(r.ID); {
	case r.ID == "":
		note.ID = fmt.Sprintf("NOTE-%d", len(b.list.Notes)+1)
	case !exists:
		return refused("there is no " + r.ID)
	}
	if err := cmp.Or(ctx.Err(), b.journal.failed); err != nil {
		return refused(err.Error())
	}
	if err := b.journal.add(entry{Request: r, Note: note}); err != nil {
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	}
	b.follow(len(b.journal.entries) - 1)
	close(b.changed)
	b.changed = make(chan struct{})
	b.meter.Count("written", 1)
	return notes.Result{Outcome: notes.Accepted, Note: note}
}

func (b *book) has(id string) bool {
	for _, n := range b.list.Notes {
		if n.ID == id {
			return true
		}
	}
	return false
}
