package supply

import (
	"context"
	"errors"
	"time"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/component"
)

// Of returns the notes of a running instance, whatever supplies them, for code that does
// not know the component host. If the instance is not running, or once it has stopped,
// every call says so. The notes of a later generation are never reached.
func Of(host *component.Host, instance string) notes.Notes {
	link, err := component.Open[notes.Notes](host, instance, Service)
	if err != nil {
		link = nil
	}
	return borrowed{link}
}

type borrowed struct {
	link *component.Link[notes.Notes]
}

// call translates the refusal of the component host into one of the contract.
func call[R any](ctx context.Context, b borrowed, fn func(context.Context, notes.Notes) (R, error)) (R, error) {
	var none R
	if b.link == nil {
		return none, notes.ErrStopped
	}
	result, err := component.Call(ctx, b.link, fn)
	if errors.Is(err, component.ErrUnavailable) {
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

// Health returns the health of one instance, as the host works it out.
func Health(host *component.Host, instance string) component.View {
	for _, view := range host.Health().Parts {
		if view.Name == instance {
			return view
		}
	}
	return component.View{Name: instance, State: component.Unknown}
}
