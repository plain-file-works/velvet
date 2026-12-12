package app

import "os"

// openLocalLock waits for exclusive access to a lock file and transfers the
// locked handle to the caller. Closing it releases the lock.
func openLocalLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	// A lock failure must not leave a file descriptor open.
	if err := lockLocalFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
