//go:build !windows

package acf

import (
	"os"
	"syscall"
)

// openBundle pins the archive file so reads continue against the opened snapshot.
func openBundle(path string) (*os.File, error) { return os.Open(path) }

// createBundleTemp stages the replacement beside its destination.
func createBundleTemp(dir string) (*os.File, error) { return os.CreateTemp(dir, ".velvet-save-*") }

// lockBundle takes a nonblocking exclusive lock for the lifetime of the file descriptor.
func lockBundle(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// publishBundle replaces the old name in one rename or links a new name only if absent.
func publishBundle(next *os.File, path string, replace bool) error {
	if replace {
		return os.Rename(next.Name(), path)
	}
	return os.Link(next.Name(), path)
}

// syncBundleDirectory persists the published name after the ZIP has been synced.
func syncBundleDirectory(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
