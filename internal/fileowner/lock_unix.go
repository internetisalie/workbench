//go:build linux || darwin

package fileowner

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Lock places a nonblocking exclusive advisory lock on file's open file description.
// The caller owns file and releases the lock by closing it.
func Lock(file *os.File) error {
	if file == nil {
		return fmt.Errorf("lock file: %w", ErrNilFile)
	}
	return lockFile(file, flockExclusive)
}

func lockFile(file *os.File, flockFn func(int) error) error {
	raw, err := file.SyscallConn()
	if err != nil {
		return fmt.Errorf("lock %s: %w", file.Name(), err)
	}
	var lockErr error
	if err := raw.Control(func(fd uintptr) {
		lockErr = retryEINTR(func() error { return flockFn(int(fd)) })
	}); err != nil {
		return fmt.Errorf("lock %s: %w", file.Name(), err)
	}
	return classifyLockError(file.Name(), lockErr)
}

func flockExclusive(fd int) error {
	return unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
}

func retryEINTR(fn func() error) error {
	for {
		err := fn()
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func classifyLockError(path string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.EWOULDBLOCK), errors.Is(err, unix.EAGAIN):
		return fmt.Errorf("lock %s: %w", path, ErrHeld)
	case errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.ENOLCK):
		return fmt.Errorf("lock %s: %w", path, ErrUnsupported)
	default:
		return fmt.Errorf("lock %s: %w", path, err)
	}
}
