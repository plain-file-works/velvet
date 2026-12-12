package app

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// lockLocalFile waits for exclusive ownership of the first byte of the dedicated lock file.
func lockLocalFile(f *os.File) error {
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &windows.Overlapped{})
}

// readLocalFile opens a snapshot with delete sharing so a writer can replace it concurrently.
func readLocalFile(path string) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.Base(path))
}

// replaceLocalFile publishes a staged sibling file through Go's handle-based Windows rename.
func replaceLocalFile(staged, path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(filepath.Base(staged), filepath.Base(path))
}
