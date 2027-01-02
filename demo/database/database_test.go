package database

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// hung only fails a test that would not end.
const hung = 10 * time.Second

func open(t *testing.T, path string) *Owner {
	t.Helper()
	owner, err := New(Config{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	return owner
}

func run(statement string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		_, err := tx.Exec(statement)
		return err
	}
}

func count(t *testing.T, access *Access, query string) (n int) {
	t.Helper()
	err := access.Transact(t.Context(), func(tx *sql.Tx) error { return tx.QueryRow(query).Scan(&n) })
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func access(t *testing.T, owner *Owner) *Access {
	t.Helper()
	borrowed, err := Borrow(owner)
	if err != nil {
		t.Fatal(err)
	}
	return borrowed
}

func TestNewAndBorrowRefuseWhatIsMissing(t *testing.T) {
	owner, err := New(Config{})
	if owner != nil || !errors.Is(err, errNoPath) || !strings.Contains(err.Error(), "storage.path") {
		t.Fatalf("New without a path = (%v, %v)", owner, err)
	}
	borrowed, err := Borrow(nil)
	if borrowed != nil || !errors.Is(err, errNilComponent) {
		t.Fatalf("Borrow(nil) = (%v, %v)", borrowed, err)
	}
}

// The file has the name given, whatever that means in a URL.
func TestPathIsNotReadAsAURL(t *testing.T) {
	for name, path := range map[string]string{
		"characters of a URL": filepath.Join(t.TempDir(), "a b?c#d%41e:f.db"),
		"two slashes":         "/" + filepath.Join(t.TempDir(), "notes.db"),
	} {
		t.Run(name, func(t *testing.T) {
			owner := open(t, path)
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("New has opened the file: %v", err)
			}
			if err := access(t, owner).Transact(t.Context(), run(`CREATE TABLE kept (x)`)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTransactStoresAllOrNothing(t *testing.T) {
	database := access(t, open(t, filepath.Join(t.TempDir(), "notes.db")))
	if err := database.Transact(t.Context(), run(`CREATE TABLE kept (x)`)); err != nil {
		t.Fatal(err)
	}
	gone := errors.New("gone")
	err := database.Transact(t.Context(), func(tx *sql.Tx) error {
		return errors.Join(run(`INSERT INTO kept VALUES (1)`)(tx), gone)
	})
	if !errors.Is(err, gone) || errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("failed work: %v", err)
	}
	if n := count(t, database, `SELECT COUNT(*) FROM kept`); n != 0 {
		t.Fatalf("stored %d rows of failed work", n)
	}
}

// A deferred foreign key makes the commit itself fail.
func TestAFailedCommitIsUnconfirmed(t *testing.T) {
	owner := open(t, filepath.Join(t.TempDir(), "notes.db"))
	if _, err := owner.pool.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	database := access(t, owner)
	for _, statement := range []string{
		`CREATE TABLE a (id INTEGER PRIMARY KEY)`,
		`CREATE TABLE b (a REFERENCES a (id) DEFERRABLE INITIALLY DEFERRED)`,
	} {
		if err := database.Transact(t.Context(), run(statement)); err != nil {
			t.Fatal(err)
		}
	}
	err := database.Transact(t.Context(), run(`INSERT INTO b VALUES (1)`))
	if !errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("failed commit: %v", err)
	}
	// The connection is usable again, with nothing of the failed transaction.
	if n := count(t, database, `SELECT COUNT(*) FROM b`); n != 0 {
		t.Fatalf("stored %d rows of a failed commit", n)
	}
}

// hold keeps a transaction of database open until release is called, at the latest when the
// test is cleaned up.
func hold(t *testing.T, database *Access) (release func()) {
	t.Helper()
	held, released := make(chan struct{}), make(chan struct{})
	var holding sync.WaitGroup
	ctx := context.WithoutCancel(t.Context()) // t.Context ends before the cleanup does
	holding.Go(func() {
		err := database.Transact(ctx, func(*sql.Tx) error {
			close(held)
			<-released
			return nil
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

// A transaction takes the writer's lock when it begins, before it has written anything.
func TestATransactionLocksOutOtherWritersFromItsStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.db")
	hold(t, access(t, open(t, path)))
	other := open(t, path)
	if _, err := other.pool.Exec(`PRAGMA busy_timeout = 0`); err != nil { // to be refused at once
		t.Fatal(err)
	}
	err := access(t, other).Transact(t.Context(), func(*sql.Tx) error {
		t.Error("began while the other held its transaction")
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("second transaction: %v", err)
	}
}

// awaitWaiter returns once a transaction waits for the connection of owner.
func awaitWaiter(t *testing.T, owner *Owner) {
	t.Helper()
	for end := time.After(hung); owner.pool.Stats().WaitCount == 0; runtime.Gosched() {
		select {
		case <-end:
			t.Fatal("no transaction waits")
		default:
		}
	}
}

// cancelledWaiter cancels a transaction of owner that waits behind a held one, and returns
// the error it ended with.
func cancelledWaiter(t *testing.T, owner *Owner) error {
	t.Helper()
	database := access(t, owner)
	hold(t, database)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	var waiting sync.WaitGroup
	t.Cleanup(waiting.Wait)
	waiting.Go(func() {
		ended <- database.Transact(ctx, func(*sql.Tx) error {
			t.Error("ran beside the held transaction")
			return nil
		})
	})
	awaitWaiter(t, owner)
	cancel()
	return <-ended
}

// loom:tc LDT-065-REQ#TC-20
func TestAWaitingTransactionIsCancelled(t *testing.T) {
	err := cancelledWaiter(t, open(t, filepath.Join(t.TempDir(), "notes.db")))
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnconfirmed) {
		t.Fatalf("cancelled while waiting: %v", err)
	}
}
