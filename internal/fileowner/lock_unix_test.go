//go:build linux || darwin

package fileowner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const testFileMode = 0o600

func openTestFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, testFileMode)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func TestLockRejectsNilAndClosedFile(t *testing.T) {
	if err := Lock(nil); !errors.Is(err, ErrNilFile) {
		t.Fatalf("Lock(nil) = %v, want %v", err, ErrNilFile)
	}
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "closed"), os.O_CREATE|os.O_RDWR, testFileMode)
	if err != nil {
		t.Fatalf("open file: %v", err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if err := file.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
	if err := Lock(file); err == nil {
		t.Fatal("Lock(closed) = nil, want error")
	}
}

func makeAliasPaths(t *testing.T, dir, path string) []string {
	t.Helper()
	symPath := filepath.Join(dir, "sym")
	if err := os.Symlink(path, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	hardPath := filepath.Join(dir, "hard")
	if err := os.Link(path, hardPath); err != nil {
		t.Fatalf("hard link: %v", err)
	}
	dotPath := dir + string(os.PathSeparator) + "." + string(os.PathSeparator) + "notes"
	if dotPath == path || !strings.Contains(dotPath, string(os.PathSeparator)+"."+string(os.PathSeparator)) {
		t.Fatalf("dot alias %q was cleaned to %q", dotPath, path)
	}
	return []string{path, dotPath, symPath, hardPath}
}

func TestLockExcludesCompetingDescriptorAndAliases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes")
	owner := openTestFile(t, path)
	if err := Lock(owner); err != nil {
		t.Fatalf("owner Lock: %v", err)
	}
	for _, alias := range makeAliasPaths(t, dir, path) {
		if err := Lock(openTestFile(t, alias)); !errors.Is(err, ErrHeld) {
			t.Fatalf("Lock(%s) = %v, want %v", alias, err, ErrHeld)
		}
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("close owner: %v", err)
	}
	if err := Lock(openTestFile(t, path)); err != nil {
		t.Fatalf("Lock after owner close: %v", err)
	}
}

func TestClassifyLockError(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want error
	}{
		{name: "nil", err: nil, want: nil},
		{name: "ewouldblock", err: unix.EWOULDBLOCK, want: ErrHeld},
		{name: "eagain", err: unix.EAGAIN, want: ErrHeld},
		{name: "eopnotsupp", err: unix.EOPNOTSUPP, want: ErrUnsupported},
		{name: "enosys", err: unix.ENOSYS, want: ErrUnsupported},
		{name: "enolck", err: unix.ENOLCK, want: ErrUnsupported},
		{name: "ebadf", err: unix.EBADF, want: unix.EBADF},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyLockError("notes", tt.err)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("classifyLockError(nil) = %v, want nil", got)
				}
				return
			}
			if !errors.Is(got, tt.want) {
				t.Fatalf("classifyLockError(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

func TestLockRetriesEINTR(t *testing.T) {
	file := openTestFile(t, filepath.Join(t.TempDir(), "retry"))
	calls := 0
	err := lockFile(file, func(int) error {
		calls++
		if calls == 1 {
			return unix.EINTR
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("lockFile = %v after %d calls, want nil after 2", err, calls)
	}
}
