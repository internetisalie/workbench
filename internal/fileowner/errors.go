// Package fileowner acquires exclusive advisory locks on open file descriptions.
package fileowner

import "errors"

var (
	// ErrNilFile indicates a missing file descriptor argument.
	ErrNilFile = errors.New("file is nil")
	// ErrHeld indicates another open file description holds the exclusive lock.
	ErrHeld = errors.New("file is locked by another writer")
	// ErrUnsupported indicates the host or filesystem does not support exclusive locks.
	ErrUnsupported = errors.New("exclusive file locking is not supported")
)
