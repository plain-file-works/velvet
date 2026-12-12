//go:build !windows

package app

import (
	"os"
	"syscall"
)

// lockLocalFile waits until other settings or OAuth writers release the lock.
func lockLocalFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

// readLocalFile opens one settings or OAuth snapshot for reading.
func readLocalFile(path string) ([]byte, error) { return os.ReadFile(path) }

// replaceLocalFile publishes a prepared sibling file over the previous snapshot.
func replaceLocalFile(staged, path string) error { return os.Rename(staged, path) }
