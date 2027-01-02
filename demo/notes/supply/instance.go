package supply

import (
	"context"
	"errors"
	"time"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

// Of returns the notes that pick reaches through handle, for code that does not know the
// container. Each call borrows the object for as long as it runs, so the container does not
// stop it meanwhile. If it is not there, or once it stops, every call says so.
func Of[T any](handle *inject.Handle[T], pick func(T) notes.Notes) notes.Notes {
	return borrowed[T]{handle: handle, pick: pick}
}

type borrowed[T any] struct {
	handle *inject.Handle[T]
	pick   func(T) notes.Notes
}

// call translates the refusal of the container into one of the contract.
func call[T, R any](ctx context.Context, b borrowed[T], fn func(context.Context, notes.Notes) (R, error)) (R, error) {
	var none R
	result, err := inject.Call(ctx, b.handle, func(ctx context.Context, provided T) (R, error) {
		return fn(ctx, b.pick(provided))
	})
	if errors.Is(err, inject.ErrUnavailable) {
		return none, notes.ErrStopped
	}
	return result, err
}

func (b borrowed[T]) List(ctx context.Context) (notes.List, error) {
	return call(ctx, b, func(ctx context.Context, n notes.Notes) (notes.List, error) { return n.List(ctx) })
}

func (b borrowed[T]) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	return call(ctx, b, func(ctx context.Context, n notes.Notes) ([]notes.Change, error) {
		return n.Changes(ctx, after, wait)
	})
}

func (b borrowed[T]) Write(ctx context.Context, r notes.Request) notes.Result {
	result, err := call(ctx, b, func(ctx context.Context, n notes.Notes) (notes.Result, error) {
		return n.Write(ctx, r), nil
	})
	if err != nil { // it was never let in
		return notes.Result{Outcome: notes.Refused, Reason: err.Error()}
	}
	return result
}

// Health returns the health of the child of app with that name. A child that failed to
// start says why.
func Health(observer *observe.Observer, app *inject.Container, child string) observe.Node {
	for _, node := range observer.View(app).Children {
		if node.Name == child {
			return node
		}
	}
	return observe.Node{Name: child, State: observe.Unknown}
}
