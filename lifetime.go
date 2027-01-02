package workbench

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
)

// queue holds the work that waits for the window's goroutine.
type queue struct {
	posted  chan struct{} // holds something after a post, until it is taken
	mu      sync.Mutex    // guards the fields below
	queued  []func()
	wake    func()
	dropped bool
}

// post runs fn on the window's goroutine, or once there is a window.
func (q *queue) post(fn func()) {
	q.mu.Lock()
	if q.dropped {
		q.mu.Unlock()
		return
	}
	q.queued = append(q.queued, fn)
	wake := q.wake
	q.mu.Unlock()
	select {
	case q.posted <- struct{}{}:
	default:
	}
	if wake != nil {
		wake()
	}
}

func (q *queue) setWake(wake func()) {
	q.mu.Lock()
	q.wake = wake
	q.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (q *queue) take() []func() {
	q.mu.Lock()
	defer q.mu.Unlock()
	queued := q.queued
	q.queued = nil
	return queued
}

// drop discards what is queued and all that is posted from now on.
func (q *queue) drop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.queued, q.dropped = nil, true
}

// lifetime is how long the workbench takes work, and what of it still runs.
type lifetime struct {
	ctx     context.Context // of requests and loadings
	cancel  context.CancelFunc
	closing bool // Close was called; for the window's goroutine
	crew
}

// crew counts the workers until no more can start and none runs.
type crew struct {
	mu      sync.Mutex // guards sealed, running and additions to workers
	sealed  bool
	running int
	workers sync.WaitGroup
	drained chan struct{} // closed once admission is sealed and every worker has returned
}

// start runs fn, which must not panic, on a goroutine that Drain waits for. Once admission
// is sealed, fn does not run.
func (c *crew) start(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sealed {
		return
	}
	c.running++
	c.workers.Go(func() {
		defer c.leave()
		fn()
	})
}

func (c *crew) leave() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running--
	c.rest()
}

// rest tells Drain once nothing runs and nothing can start. The caller holds mu.
func (c *crew) rest() {
	if c.sealed && c.running == 0 {
		close(c.drained)
	}
}

// seal closes admission: a worker is either counted by now, and waited for, or never starts.
func (l *lifetime) seal() {
	l.mu.Lock()
	l.sealed = true
	l.rest()
	l.mu.Unlock()
	l.cancel()
}

// settle runs the window's queue until no loading waits for an answer before it ends.
func settle(w *Workbench) {
	for waiting := stillWaiting(w.loads); len(waiting) > 0; waiting = stillWaiting(waiting) {
		<-w.posted
		w.runQueued()
	}
}

// stillWaiting asks each of loads whether it still waits for an answer before it ends.
func stillWaiting(loads []*Load) []*Load {
	var waiting []*Load
	for _, l := range slices.Clone(loads) {
		waits := false
		if l.beforeClose != nil {
			l.call(func() { waits = l.beforeClose() })
		}
		if waits {
			waiting = append(waiting, l)
		}
	}
	return waiting
}

// BeforeClose makes waits be called when the window closes, and again after each answer,
// until it returns false. Until then the loading does not end. True means that the loading
// still waits for an answer; what it sends meanwhile it sends with Panel.SubmitAlways.
func BeforeClose(l *Load, waits func() bool) { l.beforeClose = waits }

// OnEnd makes release run once, on the window's goroutine, when the loading fails, is
// unloaded or closes, to release what the loading owns. Call it as soon as there is
// something to release. Drain returns the errors of all releases.
func OnEnd(l *Load, release func() error) {
	if l.ended {
		runRelease(l, release)
		return
	}
	l.onEnd = append(l.onEnd, release)
}

func runRelease(l *Load, release func() error) {
	if err := contain(release); err != nil {
		l.workbench.released = append(l.workbench.released, fmt.Errorf("release of %q: %w", l.name, err))
	}
}

// Drain waits, after Close, until every request and Load.Go worker has returned, and then
// returns what the releases of the loadings have returned. If ctx ends first, it returns
// that error and may be called again.
func Drain(ctx context.Context, w *Workbench) error {
	select {
	case <-w.drained:
		return errors.Join(w.released...)
	case <-ctx.Done():
		return fmt.Errorf("workers still run: %w", ctx.Err())
	}
}
