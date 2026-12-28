package supply

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/internetisalie/workbench/demo/notes"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

// Row is one instance: its name and the module that supplies its notes.
type Row struct {
	Instance string
	Module   *inject.Module
}

// Host runs a root container and one child of it for each row.
type Host struct {
	o    *observe.Observer
	app  *inject.Container
	done chan error

	mu       sync.Mutex
	rows     map[string]Row
	children map[string]*inject.Container
	handles  map[string]*inject.Handle[notes.Notes]
}

// Start runs the rows. A row that fails to start does not fail Start.
func Start(ctx context.Context, name string, log slog.Handler, rows ...Row) (*Host, error) {
	o := observe.New(log)
	app, err := inject.NewContainer(name, o.NewModule())
	if err != nil {
		return nil, errors.Join(err, o.Close(ctx))
	}
	h := &Host{
		o: o, app: app, done: make(chan error, 1), rows: map[string]Row{},
		children: map[string]*inject.Container{}, handles: map[string]*inject.Handle[notes.Notes]{},
	}
	for _, row := range rows {
		h.rows[row.Instance] = row
	}
	// The root has to be running before it takes children, so it runs a command
	// that waits. Its context must not end with ctx: that would close the
	// children while the caller still uses them.
	started := make(chan struct{})
	go func() {
		h.done <- app.Run(context.WithoutCancel(ctx), inject.Command{Name: "host", Run: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return nil
		}})
	}()
	select {
	case <-started:
	case err := <-h.done:
		return nil, errors.Join(err, o.Close(ctx))
	}
	for _, row := range rows {
		_ = h.add(ctx, row.Instance) // the health of the instance tells
	}
	return h, nil
}

func (h *Host) add(ctx context.Context, instance string) error {
	h.mu.Lock()
	row, ok := h.rows[instance]
	h.mu.Unlock()
	if !ok {
		return fmt.Errorf("there is no instance %q", instance)
	}
	child, err := h.app.NewChild(ctx, instance, h.o.NewModule(), row.Module)
	if err != nil {
		h.mu.Lock()
		delete(h.children, instance)
		delete(h.handles, instance)
		h.mu.Unlock()
		return err
	}
	handle, err := inject.Open[notes.Notes](child)
	if err != nil {
		_ = child.Close(ctx)
		h.mu.Lock()
		delete(h.children, instance)
		delete(h.handles, instance)
		h.mu.Unlock()
		return err
	}
	h.mu.Lock()
	h.children[instance], h.handles[instance] = child, handle
	h.mu.Unlock()
	return nil
}

// Stop closes one instance.
func (h *Host) Stop(ctx context.Context, instance string) error {
	h.mu.Lock()
	child := h.children[instance]
	h.mu.Unlock()
	if child == nil {
		return fmt.Errorf("there is no running instance %q", instance)
	}
	return child.Close(ctx)
}

// Restart closes one instance and adds it again under its name.
func (h *Host) Restart(ctx context.Context, instance string) error {
	h.mu.Lock()
	child := h.children[instance]
	h.mu.Unlock()
	if child != nil {
		if err := child.Close(ctx); errors.Is(err, inject.ErrNotStopped) {
			return err
		}
	}
	return h.add(ctx, instance)
}

// Close closes everything, the containers first and then the observer.
func (h *Host) Close(ctx context.Context) error {
	err := h.app.Close(ctx)
	return errors.Join(err, h.o.Close(ctx))
}

// Metrics returns the numbers, those of closed instances included.
func (h *Host) Metrics() []observe.Sample { return h.o.Metrics(h.app) }

// Health returns the health of one instance.
func Health(host *Host, instance string) observe.Node {
	for _, node := range host.o.View(host.app).Children {
		if node.Name == instance {
			return node
		}
	}
	return observe.Node{Name: instance, State: observe.Unknown}
}
