// Package notes is the contract of the demo's service: short notes with IDs such as
// NOTE-12. It does not say where they are kept; package supply has the ways to do that.
package notes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"
)

// Notes keeps notes. Its methods can be used concurrently.
type Notes interface {
	// List returns every note. It fails if they cannot be read, and never returns an empty
	// list instead.
	List(ctx context.Context) (List, error)
	// Changes returns what changed after a position, in order. If that is nothing yet, it
	// waits for a change, but no longer than wait; nothing at all is then no error. It
	// fails with ErrTooOld if it cannot say everything that changed.
	Changes(ctx context.Context, after Position, wait time.Duration) ([]Change, error)
	// Write adds a note or gives one a new text. There is no error beside the outcome.
	Write(ctx context.Context, request Request) Result
}

type Note struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Position counts the changes of one store.
type Position int

// List holds the notes in the order they were added, as they were at a position.
type List struct {
	Notes []Note   `json:"notes"`
	At    Position `json:"at"`
}

// Change is a note as it became at a position.
type Change struct {
	At   Position `json:"at"`
	Note Note     `json:"note"`
}

// Apply returns the list after change. It does not touch l.
func (l List) Apply(change Change) List {
	notes := slices.Clone(l.Notes)
	if i := slices.IndexFunc(notes, func(n Note) bool { return n.ID == change.Note.ID }); i >= 0 {
		notes[i] = change.Note
	} else {
		notes = append(notes, change.Note)
	}
	return List{Notes: notes, At: change.At}
}

// Request asks for a note with a text, or for a new text of the note ID.
type Request struct {
	// Number is made up by whoever asks. The same request with the same number is carried
	// out once, however often it is sent; another request with that number is refused.
	Number string `json:"number"`
	ID     string `json:"id,omitempty"`
	Text   string `json:"text"`
}

const (
	// MaxText is the longest text of a note, in bytes.
	MaxText = 64 << 10

	maxName = 128 // for a number or an ID
)

// Check says what is wrong with a request by itself. Every supplier refuses with it.
func (r Request) Check() error {
	switch {
	case r.Number == "" || r.Text == "":
		return errors.New("a request needs a number and a text")
	case len(r.Text) > MaxText:
		return fmt.Errorf("the text is longer than %d bytes", MaxText)
	case len(r.Number) > maxName || len(r.ID) > maxName:
		return fmt.Errorf("the number or the ID is longer than %d bytes", maxName)
	case !utf8.ValidString(r.Number + r.ID + r.Text):
		return errors.New("the request is not valid UTF-8")
	}
	return nil
}

type Outcome string

const (
	Accepted Outcome = "accepted"
	// Refused means that this attempt has changed nothing. It says nothing about an earlier
	// one: a request that was once Unknown stays so until it is Accepted.
	Refused Outcome = "refused"
	// Unknown means that the answer was lost. The same request can be sent again.
	Unknown Outcome = "unknown"
)

// Result is the answer to a Request. Reason explains any outcome but Accepted.
type Result struct {
	Outcome Outcome `json:"outcome"`
	Note    Note    `json:"note"`
	Reason  string  `json:"reason,omitempty"`
}

var (
	// ErrTooOld asks for a new list.
	ErrTooOld = errors.New("changes since that position are no longer kept")
	// ErrUnreachable means that a server gave no usable answer.
	ErrUnreachable = errors.New("the notes server cannot be reached")
	// ErrStopped means that the service is not running.
	ErrStopped = errors.New("the notes service is not running")
)

// Following is what is known of the notes at some time.
type Following struct {
	List List
	// Known is false until the notes have been read for the first time.
	Known bool
	// Err says why List may be old, or is nil.
	Err error
}

const patience = 20 * time.Second

// Follow keeps a list up to date until ctx ends, and calls show with every change of it.
// After an error it tries again every retry, from the position it had reached.
func Follow(ctx context.Context, service Notes, retry time.Duration, show func(Following)) {
	var now Following
	relist, wait := true, time.Duration(0)
	for {
		next, changed := now, false
		if relist {
			var list List
			if list, next.Err = service.List(ctx); next.Err == nil {
				next.List, next.Known, changed, relist = list, true, true, false
			}
		} else {
			var changes []Change
			changes, next.Err = service.Changes(ctx, now.List.At, wait)
			for _, change := range changes {
				next.List, changed = next.List.Apply(change), true
			}
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(next.Err, ErrTooOld) {
			relist = true // what is shown stays until the new list is there
			continue
		}
		if changed || (next.Err == nil) != (now.Err == nil) {
			show(next)
		}
		now, wait = next, patience
		if now.Err != nil {
			wait = 0 // to learn at once that the service is back
			select {
			case <-time.After(retry):
			case <-ctx.Done():
			}
		}
	}
}
