// Package database owns the one SQLite file of an application.
package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"

	_ "modernc.org/sqlite" // registers the driver "sqlite"
)

const (
	driverName = "sqlite"
	// parameters make every transaction take the writer's lock when it begins, and wait up
	// to five seconds for another process that holds it.
	parameters = "_txlock=immediate&_pragma=busy_timeout(5000)"
)

// ErrUnconfirmed says that a commit failed: what the transaction wrote may or may not be
// stored.
var ErrUnconfirmed = errors.New("the commit is not confirmed")

var (
	errNoPath       = errors.New("storage.path is empty: name the file of the database")
	errNilComponent = errors.New("nil component")
)

// Config says where the database is.
type Config struct {
	// Path is the file of the database. The path :memory: keeps nothing.
	Path string `config:"path,default=notes.db"`
}

// Owner has the pool of the database and closes it.
type Owner struct {
	pool *sql.DB
}

// New returns the owner of the file in config. It opens nothing yet, so a file that cannot
// be used fails its first transaction.
func New(config Config) (*Owner, error) {
	if config.Path == "" {
		return nil, fmt.Errorf("new database: %w", errNoPath)
	}
	pool, err := sql.Open(driverName, dataSource(config.Path))
	if err != nil {
		return nil, fmt.Errorf("new database %q: %w", config.Path, err)
	}
	pool.SetMaxOpenConns(1) // transactions of one process take turns
	return &Owner{pool: pool}, nil
}

// dataSource is the URI of the file at path.
func dataSource(path string) string {
	escaped := (&url.URL{Path: path}).EscapedPath()
	if strings.HasPrefix(escaped, "//") {
		escaped = "//" + escaped // after an empty authority, no part of the path is read as one
	}
	return "file:" + escaped + "?" + parameters
}

// Shutdown closes the pool.
func (o *Owner) Shutdown() error {
	if err := o.pool.Close(); err != nil {
		return fmt.Errorf("close the database: %w", err)
	}
	return nil
}

// Access runs transactions on a database that somebody else owns. It cannot close it.
type Access struct {
	pool *sql.DB
}

// Borrow returns access to the database of owner.
func Borrow(owner *Owner) (*Access, error) {
	if owner == nil {
		return nil, fmt.Errorf("borrow the database: owner: %w", errNilComponent)
	}
	return &Access{pool: owner.pool}, nil
}

// Transact runs work in one transaction, which holds the writer's lock from its start. What
// work did is rolled back unless it returns nil. An error matches ErrUnconfirmed if the
// commit failed, and only then can something have been stored.
func (a *Access) Transact(ctx context.Context, work func(*sql.Tx) error) error {
	tx, err := a.pool.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin a transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // does nothing after a commit
	if err := work(tx); err != nil {
		return fmt.Errorf("transaction: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnconfirmed, err)
	}
	return nil
}
