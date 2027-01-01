package supply

import (
	"context"
	"errors"
	"time"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/inject/v2"
)

// Of returns the notes of a running instance, whatever supplies them, for code that does
// not know the host. If the instance is not running, or once it has stopped, every call
// says so. A later instance of the same name is never reached.
func Of(host *Host, instance string) notes.Notes {
	if host == nil {
		return borrowed{}
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	slot := host.slots[instance]
	if slot == nil {
		return borrowed{}
	}
	return borrowed{handle: slot.handle}
}

type borrowed struct {
	handle *inject.Handle[notes.Notes]
}

// call translates the refusal of the container into one of the contract.
func call[R any](ctx context.Context, b borrowed, fn func(context.Context, notes.Notes) (R, error)) (R, error) {
	var none R
	result, err := inject.Call(ctx, b.handle, fn)
	if errors.Is(err, inject.ErrUnavailable) {
		return none, notes.ErrStopped
	}
	return result, err
}

func (b borrowed) List(ctx context.Context) (notes.List, error) {
	return call(ctx, b, func(ctx context.Context, n notes.Notes) (notes.List, error) { return n.List(ctx) })
}

func (b borrowed) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	return call(ctx, b, func(ctx context.Context, n notes.Notes) ([]notes.Change, error) {
		return n.Changes(ctx, after, wait)
	})
}

func (b borrowed) Write(ctx context.Context, r notes.Request) notes.Result {
	result, err := call(ctx, b, func(ctx context.Context, n notes.Notes) (notes.Result, error) {
		return n.Write(ctx, r), nil
	})
	if err != nil { // it was never let in
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	return result
}
