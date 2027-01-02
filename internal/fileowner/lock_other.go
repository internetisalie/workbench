//go:build !linux && !darwin

package fileowner

import (
	"fmt"
	"os"
)

// Lock fails closed on platforms without supported open-file-description locks.
func Lock(file *os.File) error {
	if file == nil {
		return fmt.Errorf("lock file: %w", ErrNilFile)
	}
	return fmt.Errorf("lock %s: %w", file.Name(), ErrUnsupported)
}
