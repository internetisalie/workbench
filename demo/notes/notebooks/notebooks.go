// Package notebooks keeps notebooks of notes, each by its name, in one database.
package notebooks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
)

// maxChanges is how far back Changes goes. Reading the list again is cheaper then.
const maxChanges = 100

var errNilComponent = errors.New("nil component")

type storage interface {
	// Transact runs work in one transaction and rolls it back unless work returns nil.
	Transact(context.Context, func(*sql.Tx) error) error
}

// API keeps the notebooks of one database. A note is known by its notebook and its ID.
type API struct {
	storage storage
	written *wakeup
}

// New returns the notebooks in store.
func New(store storage) (*API, error) {
	if store == nil {
		return nil, fmt.Errorf("new notebooks: storage: %w", errNilComponent)
	}
	return &API{storage: store, written: &wakeup{next: make(chan struct{})}}, nil
}

// StartupContext creates the table of the notebooks if it is not there.
func (a *API) StartupContext(ctx context.Context) error {
	err := a.storage.Transact(ctx, func(tx *sql.Tx) error { return createTable(ctx, tx) })
	if err != nil {
		return fmt.Errorf("prepare the notebooks: %w", err)
	}
	return nil
}

// Book returns the notebook of that name. Its methods can be used concurrently.
func (a *API) Book(name string) notes.Notes { return book{api: a, name: name} }

// book is notes.Notes on the rows of one notebook. The position is the number of rows.
type book struct {
	api  *API
	name string
}

// in runs work on the notebook in one transaction.
func (b book) in(ctx context.Context, work func(scope) error) error {
	return b.api.storage.Transact(ctx, func(tx *sql.Tx) error {
		return work(scope{tx: tx, notebook: b.name})
	})
}

func (b book) List(ctx context.Context) (notes.List, error) {
	var list notes.List
	err := b.in(ctx, func(s scope) (err error) {
		if list.At, err = lastPosition(ctx, s); err != nil {
			return err
		}
		list.Notes, err = latestNotes(ctx, s)
		return err
	})
	if err != nil {
		return notes.List{}, fmt.Errorf("list notebook %q: %w", b.name, err)
	}
	return list, nil
}

// Changes hears of the writes made through the same API. A write by another one is seen
// when the wait ends.
func (b book) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		written := b.api.written.channel() // taken before reading, so that no write is missed
		changes, err := b.since(ctx, after)
		if err != nil || len(changes) > 0 || wait <= 0 {
			return changes, err
		}
		select {
		case <-written:
		case <-timer.C:
			return nil, nil
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for changes of notebook %q: %w", b.name, ctx.Err())
		}
	}
}

func (b book) since(ctx context.Context, after notes.Position) ([]notes.Change, error) {
	var changes []notes.Change
	err := b.in(ctx, func(s scope) error {
		last, err := lastPosition(ctx, s)
		if err != nil {
			return err
		}
		// A position ahead of the notebook belongs to another store.
		if after < 0 || after > last || last-after > maxChanges {
			return notes.ErrTooOld
		}
		changes, err = changesAfter(ctx, s, after)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("changes of notebook %q: %w", b.name, err)
	}
	return changes, nil
}

// wakeup tells those who wait that something was written.
type wakeup struct {
	mu   sync.Mutex
	next chan struct{} // closed at the next write
}

func (w *wakeup) channel() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.next
}

func (w *wakeup) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	close(w.next)
	w.next = make(chan struct{})
}
