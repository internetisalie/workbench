package notebooks_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/internetisalie/workbench/demo/database"
	"github.com/internetisalie/workbench/demo/notes"
	"github.com/internetisalie/workbench/demo/notes/notebooks"
	"github.com/internetisalie/workbench/demo/notes/notestest"
)

// hung only fails a test that would not end.
const hung = 10 * time.Second

type transact func(context.Context, func(*sql.Tx) error) error

func (t transact) Transact(ctx context.Context, work func(*sql.Tx) error) error { return t(ctx, work) }

type storage interface {
	Transact(context.Context, func(*sql.Tx) error) error
}

func open(t *testing.T, path string) (*database.Owner, *database.Access) {
	t.Helper()
	owner, err := database.New(database.Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { shutdown(t, owner) })
	access, err := database.Borrow(owner)
	if err != nil {
		t.Fatal(err)
	}
	return owner, access
}

func shutdown(t *testing.T, owner *database.Owner) {
	t.Helper()
	if err := owner.Shutdown(); err != nil {
		t.Error(err)
	}
}

func build(t *testing.T, store storage) *notebooks.API {
	t.Helper()
	api, err := notebooks.New(store)
	if err != nil {
		t.Fatal(err)
	}
	return api
}

// provider returns notebooks on store with their table in place.
func provider(t *testing.T, store storage) *notebooks.API {
	t.Helper()
	api := build(t, store)
	if err := api.StartupContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return api
}

func file(t *testing.T) string { return filepath.Join(t.TempDir(), "notes.db") }

func accepted(id, text string) notes.Result {
	return notes.Result{Outcome: notes.Accepted, Note: notes.Note{ID: id, Text: text}}
}

func refused(reason string) notes.Result {
	return notes.Result{Outcome: notes.Refused, Reason: reason}
}

// checked is a notebook whose whole answers a test requires.
type checked struct {
	t    *testing.T
	book notes.Notes
}

func (c checked) write(request notes.Request, want notes.Result) {
	c.t.Helper()
	if got := c.book.Write(c.t.Context(), request); got != want {
		c.t.Fatalf("write %+v: got %+v, want %+v", request, got, want)
	}
}

func (c checked) holds(at notes.Position, want ...notes.Note) {
	c.t.Helper()
	list, err := c.book.List(c.t.Context())
	if err != nil || list.At != at || !slices.Equal(list.Notes, want) {
		c.t.Fatalf("list: got (%+v, %v), want %+v at %d", list, err, want, at)
	}
}

// loom:tc LDT-065-REQ#TC-33a
func TestBehavior(t *testing.T) {
	_, access := open(t, file(t))
	notestest.Behavior(t, provider(t, access).Book("work"))
}

// loom:tc LDT-065-REQ#TC-06
func TestNotebooksKeepTheirOwnNumbersAndNotes(t *testing.T) {
	path := file(t)
	for range 2 { // the second time on the database as the first left it
		owner, access := open(t, path)
		api := provider(t, access)
		work, home := checked{t: t, book: api.Book("work")}, checked{t: t, book: api.Book("home")}
		work.write(notes.Request{Number: "A", Text: "tea"}, accepted("NOTE-1", "tea"))
		home.write(notes.Request{Number: "A", Text: "milk"}, accepted("NOTE-1", "milk"))
		work.holds(1, notes.Note{ID: "NOTE-1", Text: "tea"})
		home.holds(1, notes.Note{ID: "NOTE-1", Text: "milk"})
		shutdown(t, owner)
	}
}

// loom:tc LDT-065-REQ#TC-18
func TestANumberIsAnsweredAsRecorded(t *testing.T) {
	path := file(t)
	owner, access := open(t, path)
	request := notes.Request{Number: "A", Text: "tea"}
	provider(t, access).Book("work").Write(t.Context(), request) // the answer is lost
	shutdown(t, owner)

	_, access = open(t, path)
	work := checked{t: t, book: provider(t, access).Book("work")}
	work.write(request, accepted("NOTE-1", "tea"))
	work.write(notes.Request{Number: "A", Text: "milk"}, refused("another request had this number"))
	work.write(notes.Request{Number: "A", ID: "NOTE-1", Text: "tea"}, refused("another request had this number"))
	work.holds(1, notes.Note{ID: "NOTE-1", Text: "tea"})
}

// A repeat gets its recorded answer also after the note has changed.
func TestARepeatAfterALaterEdit(t *testing.T) {
	_, access := open(t, file(t))
	work := checked{t: t, book: provider(t, access).Book("work")}
	add := notes.Request{Number: "A", Text: "tea"}
	work.write(add, accepted("NOTE-1", "tea"))
	work.write(notes.Request{Number: "B", ID: "NOTE-1", Text: "milk"}, accepted("NOTE-1", "milk"))
	work.write(add, accepted("NOTE-1", "tea"))
	work.write(notes.Request{Number: "C", ID: "NOTE-2", Text: "no"}, refused("there is no NOTE-2"))
	work.holds(2, notes.Note{ID: "NOTE-1", Text: "milk"})
}

// loom:tc LDT-065-REQ#TC-20
func TestAFailedAndAnUncertainWrite(t *testing.T) {
	_, access := open(t, file(t))
	work := checked{t: t, book: provider(t, access).Book("work")}
	request := notes.Request{Number: "A", Text: "tea"}

	t.Run("fails before its commit", func(t *testing.T) {
		failsBeforeCommit(t, access, request)
		work.holds(0)
	})
	t.Run("is cancelled while it waits", func(t *testing.T) {
		cancelledWhileWaiting(t, access, request)
		work.holds(0)
	})
	t.Run("commits and reports an error", func(t *testing.T) {
		commitsAndReportsAnError(t, access, request)
	})
	work.write(request, accepted("NOTE-1", "tea"))
	work.holds(1, notes.Note{ID: "NOTE-1", Text: "tea"})
}

func failsBeforeCommit(t *testing.T, access *database.Access, request notes.Request) {
	t.Helper()
	broken := build(t, transact(func(ctx context.Context, carry func(*sql.Tx) error) error {
		return access.Transact(ctx, func(tx *sql.Tx) error {
			return errors.Join(carry(tx), errors.New("the disk is gone"))
		})
	}))
	checked{t: t, book: broken.Book("work")}.write(request, refused("transaction: the disk is gone"))
}

func commitsAndReportsAnError(t *testing.T, access *database.Access, request notes.Request) {
	t.Helper()
	uncertain := build(t, transact(func(ctx context.Context, carry func(*sql.Tx) error) error {
		if err := access.Transact(ctx, carry); err != nil {
			return err
		}
		return database.ErrUnconfirmed
	}))
	lost := notes.Result{Outcome: notes.Unknown, Reason: database.ErrUnconfirmed.Error()}
	checked{t: t, book: uncertain.Book("work")}.write(request, lost)
}

// writing writes on a goroutine that the test waits for.
func writing(t *testing.T, write func() notes.Result) <-chan notes.Result {
	t.Helper()
	answered := make(chan notes.Result, 1)
	var running sync.WaitGroup
	t.Cleanup(running.Wait)
	running.Go(func() { answered <- write() })
	return answered
}

// holdOpen runs a transaction on access, and keeps it open after inside has run until
// release is called.
func holdOpen(t *testing.T, access *database.Access, inside func(*sql.Tx) error) (release func()) {
	t.Helper()
	held, released := make(chan struct{}), make(chan struct{})
	var holding sync.WaitGroup
	ctx := context.WithoutCancel(t.Context()) // t.Context ends before the cleanup does
	holding.Go(func() {
		err := access.Transact(ctx, func(tx *sql.Tx) error {
			err := inside(tx)
			close(held)
			<-released
			return err
		})
		if err != nil {
			t.Error(err)
		}
	})
	release = sync.OnceFunc(func() { close(released); holding.Wait() })
	t.Cleanup(release)
	select {
	case <-held:
	case <-time.After(hung):
		t.Fatal("the transaction did not begin")
	}
	return release
}

// announced is access that closes calling when it is first asked for a transaction.
func announced(access *database.Access, calling chan struct{}) transact {
	announce := sync.OnceFunc(func() { close(calling) })
	return func(ctx context.Context, carry func(*sql.Tx) error) error {
		announce()
		return access.Transact(ctx, carry)
	}
}

func cancelledWhileWaiting(t *testing.T, access *database.Access, request notes.Request) {
	t.Helper()
	defer holdOpen(t, access, func(*sql.Tx) error { return nil })()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calling := make(chan struct{})
	waiting := build(t, announced(access, calling)).Book("work")
	answered := writing(t, func() notes.Result { return waiting.Write(ctx, request) })
	<-calling
	cancel() // the held transaction has the only connection, so the write has not begun
	if got, want := <-answered, refused("begin a transaction: context canceled"); got != want {
		t.Fatalf("cancelled write: got %+v, want %+v", got, want)
	}
}

// writeThroughBoth sends the same numbers through both notebooks at once and returns the
// notes in the order of their IDs.
func writeThroughBoth(t *testing.T, books [2]notes.Notes, numbers int) []notes.Note {
	t.Helper()
	answers := make([][2]notes.Result, numbers)
	var running sync.WaitGroup
	for i := range numbers {
		for side, book := range books {
			request := notes.Request{Number: fmt.Sprint(i), Text: fmt.Sprint("note ", i)}
			running.Go(func() { answers[i][side] = book.Write(t.Context(), request) })
		}
	}
	running.Wait()
	stored := make([]notes.Note, numbers)
	for i, answer := range answers {
		note := answer[0].Note
		if answer[0] != accepted(note.ID, fmt.Sprint("note ", i)) || answer[1] != answer[0] {
			t.Fatalf("number %d: %+v", i, answer)
		}
		var place int
		if _, err := fmt.Sscanf(note.ID, "NOTE-%d", &place); err != nil || place < 1 || place > numbers {
			t.Fatalf("number %d: ID %q", i, note.ID)
		}
		stored[place-1] = note
	}
	return stored
}

// loom:tc LDT-065-REQ#TC-33
func TestTwoDatabasesOnOneFile(t *testing.T) {
	path := file(t)
	_, first := open(t, path)
	_, second := open(t, path)
	books := [2]notes.Notes{provider(t, first).Book("work"), provider(t, second).Book("work")}
	stored := writeThroughBoth(t, books, 50)
	checked{t: t, book: books[0]}.holds(50, stored...)
	want := make([]notes.Change, len(stored))
	for i, note := range stored {
		want[i] = notes.Change{At: notes.Position(i + 1), Note: note}
	}
	changes, err := books[1].Changes(t.Context(), 0, 0)
	if err != nil || !slices.Equal(changes, want) {
		t.Fatalf("changes: got (%+v, %v), want %+v", changes, err, want)
	}
}

// uncommittedNote adds a note as a transaction that has not ended would leave it.
func uncommittedNote(t *testing.T) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO notes_entries VALUES ('work', 1, 'A', '', 'NOTE-1', 'tea')`)
		return err
	}
}

// loom:tc LDT-065-REQ#TC-33
func TestAWriteWaitsForTheOtherTransaction(t *testing.T) {
	path := file(t)
	_, first := open(t, path)
	_, second := open(t, path)
	provider(t, first)
	release := holdOpen(t, first, uncommittedNote(t))
	calling := make(chan struct{})
	behind := build(t, announced(second, calling)).Book("work")
	request := notes.Request{Number: "B", Text: "milk"}
	answered := writing(t, func() notes.Result { return behind.Write(t.Context(), request) })
	<-calling
	release()
	// NOTE-2 says that the second read the notebook only after the first had committed.
	if got, want := <-answered, accepted("NOTE-2", "milk"); got != want {
		t.Fatalf("the second write: got %+v, want %+v", got, want)
	}
}

type reply struct {
	changes []notes.Change
	err     error
}

// follower waits for changes of the notebook work, and says when it has read.
type follower struct {
	api     *notebooks.API
	read    chan struct{} // receives after each transaction
	replies chan reply
}

func newFollower(t *testing.T) follower {
	t.Helper()
	_, access := open(t, file(t))
	read := make(chan struct{}, 8) // more than a test runs
	api := provider(t, transact(func(ctx context.Context, carry func(*sql.Tx) error) error {
		defer func() { read <- struct{}{} }()
		return access.Transact(ctx, carry)
	}))
	<-read // that of the start
	return follower{api: api, read: read, replies: make(chan reply, 1)}
}

// follow starts to wait at the empty notebook and returns once it has read no change.
func (f follower) follow(ctx context.Context, t *testing.T) {
	t.Helper()
	var following sync.WaitGroup
	t.Cleanup(following.Wait)
	following.Go(func() {
		changes, err := f.api.Book("work").Changes(ctx, 0, time.Minute)
		f.replies <- reply{changes: changes, err: err}
	})
	f.awaitRead(t)
}

func (f follower) awaitRead(t *testing.T) {
	t.Helper()
	select {
	case <-f.read:
	case <-time.After(hung):
		t.Fatal("nothing read")
	}
}

func (f follower) reply(t *testing.T) reply {
	t.Helper()
	select {
	case got := <-f.replies:
		return got
	case <-time.After(hung):
		t.Fatal("the wait for changes did not end")
		return reply{}
	}
}

func TestAWriteEndsAWait(t *testing.T) {
	f := newFollower(t)
	f.follow(t.Context(), t)
	elsewhere := checked{t: t, book: f.api.Book("home")}
	elsewhere.write(notes.Request{Number: "A", Text: "bread"}, accepted("NOTE-1", "bread"))
	f.awaitRead(t) // of the write and of the read it woke,
	f.awaitRead(t) // in either order
	work := checked{t: t, book: f.api.Book("work")}
	work.write(notes.Request{Number: "A", Text: "tea"}, accepted("NOTE-1", "tea"))
	got := f.reply(t)
	want := []notes.Change{{At: 1, Note: notes.Note{ID: "NOTE-1", Text: "tea"}}}
	if got.err != nil || !slices.Equal(got.changes, want) {
		t.Fatalf("changes: got (%+v, %v), want %+v", got.changes, got.err, want)
	}
}

func TestAWaitEndsWithItsContext(t *testing.T) {
	t.Run("cancelled", func(t *testing.T) {
		f := newFollower(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f.follow(ctx, t)
		cancel()
		if got := f.reply(t); got.changes != nil || !errors.Is(got.err, context.Canceled) {
			t.Fatalf("got (%+v, %v)", got.changes, got.err)
		}
	})
	t.Run("past its deadline", func(t *testing.T) {
		f := newFollower(t)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		f.follow(ctx, t)
		if got := f.reply(t); got.changes != nil || !errors.Is(got.err, context.DeadlineExceeded) {
			t.Fatalf("got (%+v, %v)", got.changes, got.err)
		}
	})
}

// A failed read is an error, never an empty notebook.
func TestAFailedReadGivesNoList(t *testing.T) {
	owner, access := open(t, file(t))
	work := provider(t, access).Book("work")
	checked{t: t, book: work}.write(notes.Request{Number: "A", Text: "tea"}, accepted("NOTE-1", "tea"))
	shutdown(t, owner)
	if list, err := work.List(t.Context()); err == nil || list.Notes != nil || list.At != 0 {
		t.Fatalf("list: %+v, %v", list, err)
	}
	if changes, err := work.Changes(t.Context(), 0, 0); err == nil || changes != nil {
		t.Fatalf("changes: %+v, %v", changes, err)
	}
	got := work.Write(t.Context(), notes.Request{Number: "B", Text: "milk"})
	if got.Outcome != notes.Refused || got.Reason == "" || got.Note != (notes.Note{}) {
		t.Fatalf("write: %+v", got)
	}
}

func TestNotebooksNeedStorage(t *testing.T) {
	if api, err := notebooks.New(nil); api != nil || err == nil {
		t.Fatalf("New(nil) = (%v, %v)", api, err)
	}
}

// A file that is no database fails the start with the driver's reason and keeps its bytes.
func TestAFileThatIsNoDatabase(t *testing.T) {
	path := file(t)
	given := []byte(`{"request":{"number":"1","text":"one"},"note":{"id":"NOTE-1","text":"one"}}` + "\n")
	if err := os.WriteFile(path, given, 0o600); err != nil {
		t.Fatal(err)
	}
	_, access := open(t, path)
	err := build(t, access).StartupContext(t.Context())
	if err == nil || !strings.Contains(err.Error(), "file is not a database") {
		t.Fatalf("startup: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, given) {
		t.Fatalf("file: %q, %v", got, err)
	}
}
