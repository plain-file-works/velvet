package acf

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// openBundle pins a ZIP snapshot with delete sharing, allowing its name to be replaced while open.
func openBundle(path string) (*os.File, error) {
	return os.OpenInRoot(filepath.Dir(path), filepath.Base(path))
}

// createBundleTemp opens a unique staging file with delete sharing in the archive directory.
func createBundleTemp(dir string) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.OpenFile(".velvet-save-"+NewID(), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
}

// lockBundle takes a nonblocking exclusive byte lock for the handle's lifetime.
// Lock a byte at offset 1<<62 so the lock does not deny reads of ZIP data.
func lockBundle(f *os.File) error {
	offset := windows.Overlapped{OffsetHigh: 1 << 30}
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset)
}

// publishBundle uses Go's handle-based Windows rename so existing readers can
// keep their old snapshot. Linking a new name fails if it already exists.
func publishBundle(next *os.File, path string, replace bool) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	staged, destination := filepath.Base(next.Name()), filepath.Base(path)
	if replace {
		return root.Rename(staged, destination)
	}
	if err = root.Link(staged, destination); err != nil {
		return err
	}
	// Remove the staging link while its handle is still used by the live archive.
	_ = root.Remove(staged)
	return nil
}

// syncBundleDirectory completes publication on Windows, where a directory
// handle does not support the Unix directory sync. The ZIP itself was synced
// before publication.
func syncBundleDirectory(string) error { return nil }
