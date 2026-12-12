package acf

import (
	"encoding/json"
	"errors"
	"os"
)

// ArchivedHistory holds the decoded snapshot's original journal records until
// the caller adopts them on the archive's owning goroutine.
type ArchivedHistory struct {
	lines []json.RawMessage
}

// HistoryPending reports whether the archived journal can still be loaded.
// A completed compaction supersedes any outstanding snapshot.
func (s *Archive) HistoryPending() bool { return s.historyPending }

// SnapshotHistory captures a read-only descriptor for the currently locked ZIP.
// Invoke the returned reader once on a worker; it closes its own descriptor and
// never touches the live archive, including after a save replaces the inode.
func (s *Archive) SnapshotHistory() (func(func(Event)) (ArchivedHistory, error), error) {
	f, err := openBundle(s.path)
	if err != nil {
		return nil, err
	}
	original, err := s.file.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	snapshot, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !os.SameFile(original, snapshot) {
		f.Close()
		return nil, errors.New("session moved or replaced while open")
	}
	// read validates archived events and forwards them to a worker-owned view.
	read := func(visit func(Event)) (ArchivedHistory, error) {
		defer f.Close()
		z, err := archive(f)
		if err != nil {
			return ArchivedHistory{}, err
		}
		lines, err := readJournal(z, archivedManifest)
		if err != nil {
			return ArchivedHistory{}, err
		}
		// forward exposes decoded events while the archive retains their JSONL.
		forward := func(_ json.RawMessage, event Event) { visit(event) }
		if _, err := walkJournal(archivedManifest, lines, forward); err != nil {
			return ArchivedHistory{}, err
		}
		return ArchivedHistory{lines: lines}, nil
	}
	return read, nil
}

// AdoptHistory installs an asynchronously read journal if it is still current.
// Ordinary saves copy the archived entry unchanged, while compaction clears
// the pending flag and makes the previous snapshot stale.
func (s *Archive) AdoptHistory(history ArchivedHistory) bool {
	if !s.historyPending {
		return false
	}
	s.archived = history.lines
	s.historyPending = false
	return true
}
