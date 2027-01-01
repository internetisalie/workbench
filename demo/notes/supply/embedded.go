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

type preparedFile struct {
	file    *os.File
	info    os.FileInfo
	openErr error
}

type fileHandoff struct {
	mu       sync.Mutex
	path     string
	ready    *preparedFile
	wrapSink func(*os.File) syncWriter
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

// InFile is the row of an instance that keeps its notes in the file at path.
func InFile(instance, path, why string) Row {
	handoff := &fileHandoff{path: path}
	return Row{
		Instance: instance,
		Module: inject.NewModule("notes-file",
			inject.Provide[*journal](func(health *observe.Health) (*journal, error) {
				if health == nil {
					return nil, fmt.Errorf("new journal: health: %w", ErrNilComponent)
				}
				return &journal{path: path, health: health, handoff: handoff}, nil
			}),
			inject.Provide[notes.Notes](newBook, inject.Note(cmp.Or(why, "notes in this process"))),
			inject.Offers[notes.Notes](),
		),
		local: handoff,
	}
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
	handoff *fileHandoff
	file    *os.File
	writer  syncWriter
	entries []entry
	failed  error
}

// Startup validates the framed journal prefix before truncating an unterminated tail.
func (j *journal) Startup() (err error) {
	file, err := openJournalDescriptor(j.path, j.handoff)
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

func openJournalDescriptor(path string, handoff *fileHandoff) (*os.File, error) {
	if handoff != nil {
		if prepared, ok := handoff.claim(); ok {
			if prepared.openErr != nil {
				return nil, prepared.openErr
			}
			return prepared.file, nil
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, journalFileMode)
	if err != nil {
		return nil, err
	}
	if err := fileowner.Lock(file); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	return file, nil
}

func (j *journal) loadAndRepair() error {
	data, err := io.ReadAll(j.file)
	if err != nil {
		return fmt.Errorf("read %s: %w", j.path, err)
	}
	entries, end, err := parseJournalData(j.path, data)
	if err != nil {
		return err
	}
	if int64(len(data)) != end {
		if err := j.file.Truncate(end); err != nil {
			return fmt.Errorf("truncate %s: %w", j.path, err)
		}
	}
	if _, err := j.file.Seek(end, io.SeekStart); err != nil {
		return fmt.Errorf("seek %s: %w", j.path, err)
	}
	j.writer = selectJournalWriter(j.file, j.handoff)
	j.entries = entries
	return nil
}

func selectJournalWriter(file *os.File, handoff *fileHandoff) syncWriter {
	if handoff != nil && handoff.wrapSink != nil {
		return handoff.wrapSink(file)
	}
	return file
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
	entries []entry
	list    notes.List
	numbers map[string]int
	changed chan struct{}
}

func (p *publishedBook) init(entries []entry) {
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
	return notes.List{Notes: slices.Clone(p.list.Notes), At: p.list.At}
}

func (p *publishedBook) since(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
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

// book is notes.Notes on top of a journal. Writers serialize on writeMu while readers
// take only the short pubMu lock and never block on disk I/O.
type book struct {
	meter   *observe.Meter
	timeout timeoutFunc
	journal *journal
	since   func(notes.Position) ([]notes.Change, <-chan struct{}, error)

	writeMu sync.Mutex
	pubMu   sync.Mutex
	state   publishedBook
}

func newBook(j *journal, meter *observe.Meter, timeout timeoutFunc) (notes.Notes, error) {
	if j == nil {
		return nil, fmt.Errorf("new book: journal: %w", ErrNilComponent)
	}
	if meter == nil {
		return nil, fmt.Errorf("new book: meter: %w", ErrNilComponent)
	}
	if timeout == nil {
		return nil, fmt.Errorf("new book: timeout: %w", ErrNilComponent)
	}
	b := &book{journal: j, meter: meter, timeout: timeout}
	b.since = func(after notes.Position) ([]notes.Change, <-chan struct{}, error) {
		return readBookSince(b, after)
	}
	b.state.init(nil)
	return b, nil
}

// Startup runs after that of the journal, which has read the file by then.
func (b *book) Startup() error {
	b.pubMu.Lock()
	b.state.init(b.journal.entries)
	b.pubMu.Unlock()
	return nil
}

func (b *book) List(context.Context) (notes.List, error) {
	b.pubMu.Lock()
	list := b.state.snapshot()
	b.pubMu.Unlock()
	return list, nil
}

func (b *book) Changes(ctx context.Context, after notes.Position, wait time.Duration) ([]notes.Change, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	changes, changed, err := b.since(after)
	if err != nil || len(changes) > 0 || wait <= 0 {
		return changes, err
	}
	return waitBookChanges(ctx, b, changeWait{after: after, wait: wait, changed: changed})
}

func (b *book) Write(ctx context.Context, r notes.Request) notes.Result {
	if err := r.Check(); err != nil {
		return refusedResult(err.Error())
	}
	b.writeMu.Lock()
	defer b.writeMu.Unlock()
	note, doneResult, done := planBookWrite(b, r)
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
	publishBookEntry(b, e)
	return notes.Result{Outcome: notes.Accepted, Note: note}
}

type changeWait struct {
	after   notes.Position
	wait    time.Duration
	changed <-chan struct{}
}

func readBookSince(b *book, after notes.Position) ([]notes.Change, <-chan struct{}, error) {
	b.pubMu.Lock()
	defer b.pubMu.Unlock()
	return b.state.since(after)
}

func waitBookChanges(ctx context.Context, b *book, req changeWait) ([]notes.Change, error) {
	waitCtx, cancel := b.timeout(ctx, req.wait)
	defer cancel()
	changed := req.changed
	for {
		select {
		case <-changed:
			changes, nextChanged, err := b.since(req.after)
			if err != nil || len(changes) > 0 {
				return changes, err
			}
			changed = nextChanged
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, nil
		}
	}
}

func planBookWrite(b *book, r notes.Request) (notes.Note, notes.Result, bool) {
	b.pubMu.Lock()
	defer b.pubMu.Unlock()
	return b.state.planWrite(r)
}

func publishBookEntry(b *book, e entry) {
	b.pubMu.Lock()
	b.state.publish(e)
	b.pubMu.Unlock()
	b.meter.Count("written", 1)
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
