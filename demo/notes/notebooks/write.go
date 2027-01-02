package notebooks

import (
	"context"
	"errors"
	"fmt"

	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
)

// refusal is why a request changed nothing.
type refusal string

func (r refusal) Error() string { return string(r) }

// Write carries out a request once. Its row is both the new text of the note and the record
// of the request, so that neither can be stored alone.
func (b book) Write(ctx context.Context, request notes.Request) notes.Result {
	if err := request.Check(); err != nil {
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	var note notes.Note
	err := b.in(ctx, func(s scope) (err error) {
		note, err = carryOut(ctx, s, request)
		return err
	})
	result := outcome(note, err)
	if result.Outcome != notes.Refused {
		b.api.written.wake()
	}
	return result
}

// outcome is what a transaction that ended with err says about its request.
func outcome(note notes.Note, err error) notes.Result {
	var reason refusal
	switch {
	case err == nil:
		return notes.Result{Outcome: notes.Accepted, Note: note}
	case errors.Is(err, database.ErrUnconfirmed):
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	case errors.As(err, &reason):
		return notes.Result{Outcome: notes.Refused, Reason: string(reason)}
	default:
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
}

// carryOut answers a number that is known as before, and stores the note of a new one.
func carryOut(ctx context.Context, s scope, request notes.Request) (notes.Note, error) {
	earlier, found, err := recorded(ctx, s, request.Number)
	if err != nil {
		return notes.Note{}, err
	}
	if !found {
		return store(ctx, s, request)
	}
	if earlier.requestedID != request.ID || earlier.note.Text != request.Text {
		return notes.Note{}, refusal("another request had this number")
	}
	return earlier.note, nil
}

func store(ctx context.Context, s scope, request notes.Request) (notes.Note, error) {
	id, err := noteID(ctx, s, request.ID)
	if err != nil {
		return notes.Note{}, err
	}
	last, err := lastPosition(ctx, s)
	if err != nil {
		return notes.Note{}, err
	}
	added := entry{
		position: last + 1, number: request.Number, requestedID: request.ID,
		note: notes.Note{ID: id, Text: request.Text},
	}
	if err := insert(ctx, s, added); err != nil {
		return notes.Note{}, err
	}
	return added.note, nil
}

// noteID is the ID of the note a new request leads to.
func noteID(ctx context.Context, s scope, requested string) (string, error) {
	if requested == "" {
		count, err := countNotes(ctx, s)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("NOTE-%d", count+1), nil
	}
	has, err := hasNote(ctx, s, requested)
	if err != nil {
		return "", err
	}
	if !has {
		return "", refusal("there is no " + requested)
	}
	return requested, nil
}
