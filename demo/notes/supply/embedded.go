// Package supply has the two ways to provide the demo's notes, as components of the
// product: from a file in this process, or from a server.
package supply

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/internal/fileowner"

	"code.internetisalie.net/glimmer/inject/v2"
	"code.internetisalie.net/glimmer/inject/v2/observe"
)

const (
	journalFileMode = 0o600
	maxChanges      = 100
)

type timeoutFunc = func(context.Context, time.Duration) (context.Context, context.CancelFunc)

type syncWriter interface {
	io.Writer
	Sync() error
}

type turnGate interface {
	Acquire(context.Context) error
	Release()
}

type channelGate struct {
	busy chan struct{}
}

func newTurnGate() turnGate {
	return channelGate{busy: make(chan struct{}, 1)}
}

func (g channelGate) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case g.busy <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-g.busy
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g channelGate) Release() {
	<-g.busy
}

type bookStore interface {
	init([]entry)
	snapshot() notes.List
	since(notes.Position) ([]notes.Change, <-chan struct{}, error)
	planWrite(notes.Request) (notes.Note, notes.Result, bool)
	publish(entry)
}

type preparedFile struct {
	file    *os.File
	info    os.FileInfo
	openErr error
}

type fileHandoff struct {
	mu    sync.Mutex
	path  string
	ready *preparedFile
}

func (f *fileHandoff) stage(p *preparedFile) {
	f.mu.Lock()
	f.ready = p
	f.mu.Unlock()
}

func (f *fileHandoff) claim() (*preparedFile, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ready == nil {
		return nil, false
	}
	p := f.ready
	f.ready = nil
	return p, true
}

func (f *fileHandoff) releaseUnclaimed() {
	f.mu.Lock()
	p := f.ready
	f.ready = nil
	f.mu.Unlock()
	if p != nil && p.file != nil {
		_ = p.file.Close()
	}
}

type localRowOptions struct {
	path     string
	why      string
	wrapSink func(*os.File) syncWriter
	newStore func() bookStore
	newGate  func() turnGate
}

// InFile is the row of an instance that keeps its notes in the file at path.
func InFile(instance, path, why string) Row {
	return inFile(instance, localRowOptions{
		path:     path,
		why:      why,
		wrapSink: fileSyncWriter,
		newStore: newPublishedStore,
		newGate:  newTurnGate,
	})
}

func fileSyncWriter(file *os.File) syncWriter { return file }

func inFile(instance string, opts localRowOptions) Row {
	handoff := &fileHandoff{path: opts.path}
	return Row{
		Instance: instance,
		Module: inject.NewModule("notes-file",
			inject.Provide[*journal](func(health *observe.Health) (*journal, error) {
				return newJournal(journalOptions{health: health, handoff: handoff, wrapSink: opts.wrapSink})
			}),
			inject.Provide[notes.Notes](func(j *journal, meter *observe.Meter, timeout timeoutFunc) (notes.Notes, error) {
				return newBook(bookOptions{
					journal: j,
					meter:   meter,
					timeout: timeout,
					store:   buildStore(opts.newStore),
					gate:    buildGate(opts.newGate),
				})
			}, inject.Note(cmp.Or(opts.why, "notes in this process"))),
			inject.Offers[notes.Notes](),
		),
		local: handoff,
	}
}

func buildStore(fn func() bookStore) bookStore {
	if fn == nil {
		return nil
	}
	return fn()
}

func buildGate(fn func() turnGate) turnGate {
	if fn == nil {
		return nil
	}
	return fn()
}

// entry is a request that was carried out, with the note it led to. Requests are kept so
// that a number is still known after a restart.
type entry struct {
	Request notes.Request `json:"request"`
	Note    notes.Note    `json:"note"`
}

type journalOptions struct {
	health   *observe.Health
	handoff  *fileHandoff
	wrapSink func(*os.File) syncWriter
}

func newJournal(opts journalOptions) (*journal, error) {
	if opts.health == nil {
		return nil, fmt.Errorf("new journal: health: %w", ErrNilComponent)
	}
	if opts.handoff == nil {
		return nil, fmt.Errorf("new journal: handoff: %w", ErrNilComponent)
	}
	if opts.wrapSink == nil {
		return nil, fmt.Errorf("new journal: writer: %w", ErrNilComponent)
	}
	return &journal{health: opts.health, handoff: opts.handoff, wrapSink: opts.wrapSink}, nil
}

// journal is a file with one entry a line. Entries are only ever added.
type journal struct {
	health   *observe.Health
	handoff  *fileHandoff
	wrapSink func(*os.File) syncWriter
	file     *os.File
	writer   syncWriter
	entries  []entry
	failed   error
}

// Startup validates the framed journal prefix before truncating an unterminated tail.
func (j *journal) Startup() (err error) {
	file, err := openJournalDescriptor(j.handoff)
	if err != nil {
		return err
	}
	j.file = file
	defer func() {
		if err != nil {
			err = errors.Join(err, j.file.Close())
			j.file = nil
			j.writer = nil
		}
	}()
	return j.loadAndRepair()
}

func openJournalDescriptor(handoff *fileHandoff) (*os.File, error) {
	if prepared, ok := handoff.claim(); ok {
		if prepared.openErr != nil {
			return nil, prepared.openErr
		}
		return prepared.file, nil
	}
	file, err := os.OpenFile(handoff.path, os.O_CREATE|os.O_RDWR, journalFileMode)
	if err != nil {
		return nil, err
	}
	if err := fileowner.Lock(file); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (j *journal) loadAndRepair() error {
	path := j.handoff.path
	data, err := io.ReadAll(j.file)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	entries, end, err := parseJournalData(path, data)
	if err != nil {
		return err
	}
	if int64(len(data)) != end {
		if err := j.file.Truncate(end); err != nil {
			return fmt.Errorf("truncate %s: %w", path, err)
		}
	}
	if _, err := j.file.Seek(end, io.SeekStart); err != nil {
		return fmt.Errorf("seek %s: %w", path, err)
	}
	j.writer = j.wrapSink(j.file)
	j.entries = entries
	return nil
}

func (j *journal) Shutdown() error {
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	j.writer = nil
	return err
}

// append writes and syncs one line. Any append or sync error poisons further writes until reopen.
func (j *journal) append(e entry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("marshal journal entry: %w", err)
	}
	line = append(line, journalLineFeed)
	if _, err = j.writer.Write(line); err == nil {
		err = j.writer.Sync()
	}
	if err != nil {
		j.failed = err
		j.health.Report(observe.Failed, err.Error())
		return err
	}
	return nil
}

type publishedBook struct {
	mu      sync.Mutex
	entries []entry
	list    notes.List
	numbers map[string]int
	changed chan struct{}
}

func newPublishedStore() bookStore {
	p := &publishedBook{}
	p.init(nil)
	return p
}

func (p *publishedBook) init(entries []entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.entries = make([]entry, len(entries))
	copy(p.entries, entries)
	p.numbers = make(map[string]int, len(entries))
	p.list = notes.List{}
	for i := range p.entries {
		e := p.entries[i]
		p.numbers[e.Request.Number] = i
		p.list = p.list.Apply(notes.Change{At: notes.Position(i + 1), Note: e.Note})
	}
	p.changed = make(chan struct{})
}

func (p *publishedBook) snapshot() notes.List {
	p.mu.Lock()
	defer p.mu.Unlock()
	return notes.List{Notes: slices.Clone(p.list.Notes), At: p.list.At}
}

func (p *publishedBook) since(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if after < 0 || after > p.list.At || p.list.At-after > maxChanges {
		return nil, nil, notes.ErrTooOld
	}
	count := int(p.list.At - after)
	if count == 0 {
		return nil, p.changed, nil
	}
	changes := make([]notes.Change, count)
	for i := range count {
		pos := after + notes.Position(i)
		changes[i] = notes.Change{At: pos + 1, Note: p.entries[pos].Note}
	}
	return changes, p.changed, nil
}

func (p *publishedBook) planWrite(r notes.Request) (notes.Note, notes.Result, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i, ok := p.numbers[r.Number]; ok {
		if e := p.entries[i]; e.Request == r {
			return notes.Note{}, notes.Result{Outcome: notes.Accepted, Note: e.Note}, true
		}
		return notes.Note{}, refusedResult("another request had this number"), true
	}
	if r.ID == "" {
		id := fmt.Sprintf("NOTE-%d", len(p.list.Notes)+1)
		return notes.Note{ID: id, Text: r.Text}, notes.Result{}, false
	}
	if !hasNote(p.list.Notes, r.ID) {
		return notes.Note{}, refusedResult("there is no " + r.ID), true
	}
	return notes.Note{ID: r.ID, Text: r.Text}, notes.Result{}, false
}

func (p *publishedBook) publish(e entry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	idx := len(p.entries)
	next := make([]entry, idx+1)
	copy(next, p.entries)
	next[idx] = e
	p.entries = next
	p.numbers[e.Request.Number] = idx
	p.list = p.list.Apply(notes.Change{At: notes.Position(idx + 1), Note: e.Note})
	close(p.changed)
	p.changed = make(chan struct{})
}

type bookOptions struct {
	journal *journal
	meter   *observe.Meter
	timeout timeoutFunc
	store   bookStore
	gate    turnGate
}

// book is notes.Notes on top of a journal. Writers serialize through gate without
// holding a mutex over disk I/O or store locks.
type book struct {
	meter   *observe.Meter
	timeout timeoutFunc
	journal *journal
	store   bookStore
	gate    turnGate
}

func newBook(opts bookOptions) (notes.Notes, error) {
	if opts.journal == nil {
		return nil, fmt.Errorf("new book: journal: %w", ErrNilComponent)
	}
	if opts.meter == nil {
		return nil, fmt.Errorf("new book: meter: %w", ErrNilComponent)
	}
	if opts.timeout == nil {
		return nil, fmt.Errorf("new book: timeout: %w", ErrNilComponent)
	}
	if opts.store == nil {
		return nil, fmt.Errorf("new book: store: %w", ErrNilComponent)
	}
	if opts.gate == nil {
		return nil, fmt.Errorf("new book: gate: %w", ErrNilComponent)
	}
	return &book{
		journal: opts.journal,
		meter:   opts.meter,
		timeout: opts.timeout,
		store:   opts.store,
		gate:    opts.gate,
	}, nil
}

// Startup runs after that of the journal, which has read the file by then.
func (b *book) Startup() error {
	b.store.init(b.journal.entries)
	return nil
}

func (b *book) List(ctx context.Context) (notes.List, error) {
	if err := ctx.Err(); err != nil {
		return notes.List{}, err
	}
	return b.store.snapshot(), nil
}

func (b *book) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	changes, changed, err := b.store.since(after)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil || len(changes) > 0 || wait <= 0 {
		return changes, err
	}
	return waitBookChanges(ctx, b, changeWait{after: after, wait: wait, changed: changed})
}

func (b *book) Write(ctx context.Context, r notes.Request) notes.Result {
	if err := r.Check(); err != nil {
		return refusedResult(err.Error())
	}
	if err := b.gate.Acquire(ctx); err != nil {
		return refusedResult(err.Error())
	}
	defer b.gate.Release()
	note, doneResult, done := b.store.planWrite(r)
	if done {
		return doneResult
	}
	if err := cmp.Or(b.journal.failed, ctx.Err()); err != nil {
		return refusedResult(err.Error())
	}
	e := entry{Request: r, Note: note}
	if err := b.journal.append(e); err != nil {
		return notes.Result{Outcome: notes.Unknown, Reason: err.Error()}
	}
	b.store.publish(e)
	b.meter.Count("written", 1)
	return notes.Result{Outcome: notes.Accepted, Note: note}
}

type changeWait struct {
	after   notes.Position
	wait    time.Duration
	changed <-chan struct{}
}

func waitBookChanges(ctx context.Context, b *book, req changeWait) ([]notes.Change, error) {
	waitCtx, cancel := b.timeout(ctx, req.wait)
	defer cancel()
	changed := req.changed
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCtx.Done():
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, nil
		case <-changed:
			changes, nextChanged, done, err := rereadBookChanges(ctx, b, req.after)
			if done {
				return changes, err
			}
			changed = nextChanged
		}
	}
}

func rereadBookChanges(ctx context.Context, b *book, after notes.Position) ([]notes.Change, <-chan struct{}, bool, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, nil, true, ctxErr
	}
	changes, nextChanged, err := b.store.since(after)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, nil, true, ctxErr
	}
	if err != nil || len(changes) > 0 {
		return changes, nil, true, err
	}
	return nil, nextChanged, false, nil
}

func refusedResult(reason string) notes.Result {
	return notes.Result{Outcome: notes.Refused, Reason: reason}
}

func hasNote(all []notes.Note, id string) bool {
	for i := range all {
		if all[i].ID == id {
			return true
		}
	}
	return false
}
