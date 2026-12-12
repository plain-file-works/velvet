package acf

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const formatVersion = "0.1.0"
const versionEntry = "meta/format_version"
const workingDirEntry = "meta/working_dir"
const lastWorkingDirEntry = "meta/working_dir_last"
const keepFullHistoryEntry = "meta/keep_full_history"
const systemPromptOverrideEntry = "meta/system_prompt_override"
const conversationRulesEntry = "AGENTS.md"
const manifest = "conversation.jsonl"
const archivedManifest = "archive.jsonl"

// archive opens a ZIP reader over the locked descriptor so parsing and locking refer to the same
// file.
func archive(f *os.File) (*zip.Reader, error) {
	fi, e := f.Stat()
	if e != nil {
		return nil, e
	}
	return zip.NewReader(f, fi.Size())
}

// checkPath verifies that the conversation pathname still identifies the open file before a
// replacement is published.
func (s *Archive) checkPath() error {
	current, e := os.Lstat(s.path)
	if e != nil {
		return e
	}
	fi, e := s.file.Stat()
	if e != nil {
		return e
	}
	if !os.SameFile(fi, current) {
		return errors.New("session moved or replaced while open")
	}
	return nil
}

// Open locks an existing archive or creates an empty one. It visits decoded events
// in journal order before returning. The caller must close the archive.
func Open(path string, visit func(Event)) (*Archive, error) {
	return open(path, visit, false, true)
}

// OpenActive restores the active journal and records whether archived history
// is available to load separately. The caller must close the archive.
func OpenActive(path string, visit func(Event)) (*Archive, error) {
	return open(path, visit, true, true)
}

// ReadActive reads the active journal from an existing ZIP snapshot. A live
// writer can replace the pathname while this reader retains the original inode.
func ReadActive(path string, visit func(Event)) (*Archive, error) {
	return open(path, visit, true, false)
}

// open restores the requested journals and releases the descriptor on error.
// Only a writer takes an exclusive lock and can create a missing archive.
func open(path string, visit func(Event), deferHistory, writable bool) (*Archive, error) {
	if !strings.HasSuffix(path, ".acf.zip") {
		return nil, errors.New("expected a .acf.zip session")
	}
	s := &Archive{path: path}
	f, e := openBundle(path)
	if writable && errors.Is(e, os.ErrNotExist) {
		e = s.save(nil, nil)
		if e != nil {
			if s.file != nil {
				s.file.Close()
			}
			return nil, e
		}
		return s, nil
	}
	if e != nil {
		return nil, e
	}
	s.file = f
	if writable {
		if e = lockBundle(f); e != nil {
			e = fmt.Errorf("session is busy: %w", e)
		} else {
			e = s.checkPath()
		}
	}
	if e == nil {
		e = s.read(visit, deferHistory)
	}
	if e != nil {
		f.Close()
		return nil, e
	}
	return s, nil
}

// read restores metadata and replays complete JSONL events in order, reporting malformed events
// with their journal line number.
func (s *Archive) read(visit func(Event), deferHistory bool) error {
	z, e := archive(s.file)
	if e != nil {
		return e
	}
	version, err := fs.ReadFile(z, versionEntry)
	if err != nil {
		return err
	}
	if string(version) != formatVersion {
		return errors.New("unsupported ACF version")
	}
	// An absent working directory means tools use the folder containing the archive.
	stored, err := fs.ReadFile(z, workingDirEntry)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.workingDir = string(stored)
	// No previous prompt means there is no directory change to announce.
	last, err := fs.ReadFile(z, lastWorkingDirEntry)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.lastWorkingDir = string(last)
	// An absent retention preference is the default that drops summarized history.
	retention, err := fs.ReadFile(z, keepFullHistoryEntry)
	switch {
	case err == nil:
		if string(retention) != "true" {
			return errors.New("invalid full history setting")
		}
		s.keepFullHistory = true
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	s.systemPromptOverride, err = readOptionalText(z, systemPromptOverrideEntry)
	if err != nil {
		return err
	}
	rules, err := readOptionalText(z, conversationRulesEntry)
	if err != nil {
		return err
	}
	if rules != nil {
		s.conversationRules = *rules
	}
	if deferHistory {
		// Inspect the ZIP directory without opening or decoding the archived log.
		for _, entry := range z.File {
			if entry.Name == archivedManifest {
				s.historyPending = true
				break
			}
		}
	} else {
		s.archived, err = readJournal(z, archivedManifest)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	s.messages, err = readJournal(z, manifest)
	if err != nil {
		return err
	}
	s.lastUserID, err = s.replay(visit)
	return err
}

// readOptionalText reads instructions exactly as stored. Nil means no entry, distinct from an empty file.
func readOptionalText(z *zip.Reader, name string) (*string, error) {
	data, err := fs.ReadFile(z, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	// Reject bytes that JSON encoding would silently change in the instructions.
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("%s must contain UTF-8 text", name)
	}
	return new(string(data)), nil
}

// readJournal reads the JSONL records from one ZIP member. A final line
// without a newline is valid so users can save the journal in a text editor.
func readJournal(z *zip.Reader, name string) ([]json.RawMessage, error) {
	f, err := z.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines []json.RawMessage
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			lines = append(lines, json.RawMessage(line))
		}
		if err == io.EOF {
			return lines, nil
		}
	}
}

// loadEvent decodes one journal event and tracks its interruption anchor and
// resource declarations. References must resolve within the same journal.
func (s *Archive) loadEvent(data []byte, resources map[string]bool, allowSummary bool) (Event, error) {
	var ev struct {
		Type        string
		EventID     string `json:"event_id"`
		MessageID   string `json:"message_id"`
		Annotations struct {
			Text string `json:"interrupted_text"`
		}
	}
	if err := json.Unmarshal(data, &ev); err != nil {
		return Event{}, err
	}
	if ev.EventID == "" {
		return Event{}, errors.New("missing event ID")
	}
	switch ev.Type {
	case "annotation":
		// An interruption belongs to the latest user prompt or the leading summary that replaced it.
		if s.lastUserID == "" || ev.MessageID != s.lastUserID {
			return Event{}, errors.New("invalid interruption reference")
		}
		return Event{Interrupted: ev.Annotations.Text}, nil
	case "resource":
		var r Resource
		if err := json.Unmarshal(data, &r); err != nil {
			return Event{}, err
		}
		if r.ID == "" {
			return Event{}, errors.New("missing resource ID")
		}
		resources[r.ID] = true
		return Event{Resource: &r}, nil
	case "compaction":
		if !allowSummary {
			return Event{}, errors.New("compaction summary must be the first event in conversation.jsonl")
		}
		var summary Compaction
		if err := json.Unmarshal(data, &summary); err != nil {
			return Event{}, err
		}
		// The summary is replayed as a user message and must contain text to include in model input.
		var msg struct{ Role, Content string }
		if err := json.Unmarshal(summary.Message, &msg); err != nil || msg.Role != "user" || strings.TrimSpace(msg.Content) == "" {
			return Event{}, errors.New("invalid compaction summary")
		}
		// A leading summary can anchor an interruption after its user prompt was removed.
		if summary.Covered != 0 {
			return Event{}, errors.New("compaction summary must have covered: 0")
		}
		s.lastUserID = ev.EventID
		return Event{Compaction: &summary}, nil
	case "message":
		var m Record
		if err := json.Unmarshal(data, &m); err != nil {
			return Event{}, err
		}
		msg := m.Message
		// A tool batch uses an assistant call message followed by a user-role result message.
		if m.ID == "" || (msg.Role != "assistant" && msg.Role != "user") ||
			(len(msg.Tools) > 0 && msg.Role != "assistant") ||
			(len(msg.Results) > 0 && (msg.Role != "user" || msg.Content != "" || len(msg.Images)+len(msg.Reasoning) > 0)) {
			return Event{}, errors.New("unsupported ACF message")
		}
		for _, id := range msg.Images {
			if !resources[id] {
				return Event{}, fmt.Errorf("missing image resource %s", id)
			}
		}
		for _, result := range msg.Results {
			for _, id := range result.Images {
				if !resources[id] {
					return Event{}, fmt.Errorf("missing image resource %s", id)
				}
			}
		}
		// Tool output uses the user role but an interruption belongs to the human prompt.
		if msg.IsUserPrompt() {
			s.lastUserID = m.ID
		}
		return Event{Message: &m}, nil
	default:
		return Event{}, fmt.Errorf("unsupported event %q", ev.Type)
	}
}

// memberChanges maps old ZIP names to their new names. An empty destination
// drops a member, and an absent key copies the member unchanged.
type memberChanges map[string]string

// save writes and syncs a replacement ZIP while the old file remains locked.
// Publication transfers the live descriptor to the locked replacement before
// the platform's final sync, which can still report an error.
func (s *Archive) save(additions []Attachment, changes memberChanges) error {
	dir := filepath.Dir(s.path)
	next, e := createBundleTemp(dir)
	if e != nil {
		return e
	}
	// Remove the staging path on every exit and close the descriptor unless it became the live archive.
	defer func() {
		if next != s.file {
			next.Close()
		}
		os.Remove(next.Name())
	}()
	if e = lockBundle(next); e != nil {
		return fmt.Errorf("session is busy: %w", e)
	}
	old := s.file
	w := zip.NewWriter(next)
	if old != nil {
		fi, e := old.Stat()
		if e != nil {
			return e
		}
		if e = next.Chmod(fi.Mode().Perm()); e != nil {
			return e
		}
		z, e := archive(old)
		if e != nil {
			return e
		}
		// Copy compressed data directly. For moved resources only the name
		// changes, so compaction does not have to decode or re-encode an image.
		for _, entry := range z.File {
			name, changed := changes[entry.Name]
			if entry.Name == manifest || entry.Name == versionEntry || entry.Name == workingDirEntry ||
				entry.Name == lastWorkingDirEntry ||
				entry.Name == keepFullHistoryEntry || (changed && name == "") {
				continue
			}
			if changed {
				renamed := *entry
				renamed.Name = name
				entry = &renamed
			}
			if e = w.Copy(entry); e != nil {
				return e
			}
		}
	}
	for _, a := range additions {
		info := a.Info
		info.archived = false
		name := info.memberName()
		if name == "" {
			return fmt.Errorf("invalid image resource %q", info.ID)
		}
		p, e := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if e != nil {
			return e
		}
		if _, e = p.Write(a.Data); e != nil {
			return e
		}
	}
	// Optional settings exist only when selected. The version is required.
	if s.workingDir != "" {
		if e = writeMetadata(w, workingDirEntry, s.workingDir); e != nil {
			return e
		}
	}
	if s.lastWorkingDir != "" {
		if e = writeMetadata(w, lastWorkingDirEntry, s.lastWorkingDir); e != nil {
			return e
		}
	}
	if s.keepFullHistory {
		if e = writeMetadata(w, keepFullHistoryEntry, "true"); e != nil {
			return e
		}
	}
	if e = writeMetadata(w, versionEntry, formatVersion); e != nil {
		return e
	}
	if e = writeJournal(w, manifest, s.messages); e != nil {
		return e
	}
	// Only compaction replaces the archived log. Ordinary writes copy the
	// compressed member even when its contents have not been loaded.
	if _, replaced := changes[archivedManifest]; replaced && len(s.archived) > 0 {
		if e = writeJournal(w, archivedManifest, s.archived); e != nil {
			return e
		}
	}
	if e = w.Close(); e != nil {
		return e
	}
	if e = next.Sync(); e != nil {
		return e
	}
	// An existing archive may have been moved or replaced while this snapshot was built.
	if old != nil {
		if e = s.checkPath(); e != nil {
			return e
		}
	}
	if e = publishBundle(next, s.path, old != nil); e != nil {
		return e
	}
	s.file = next
	if old != nil {
		old.Close()
	}
	return syncBundleDirectory(dir)
}

// writeJournal writes one JSON object per line to the staged ZIP. Failures
// leave both journals in the original ZIP untouched.
func writeJournal(w *zip.Writer, name string, lines []json.RawMessage) error {
	part, err := w.Create(name)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if _, err = part.Write(line); err != nil {
			return err
		}
		if _, err = part.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return nil
}

// writeMetadata creates a plain-text ZIP entry without adding a line ending.
// A failure leaves the caller's staging archive unpublished.
func writeMetadata(w *zip.Writer, name, value string) error {
	part, err := w.Create(name)
	if err != nil {
		return err
	}
	_, err = io.WriteString(part, value)
	return err
}

// LastWorkingDir returns the absolute directory of the last submitted prompt.
func (s *Archive) LastWorkingDir() string { return s.lastWorkingDir }

// WorkingDir returns the stored path. An absent entry uses the archive directory.
func (s *Archive) WorkingDir() string { return s.workingDir }

// SetWorkingDir stages the new path and adopts it only when the archive
// replacement becomes visible, using the same publication path as journal writes.
func (s *Archive) SetWorkingDir(path string) error {
	if path == s.workingDir {
		return nil
	}
	next := *s
	next.workingDir = path
	return s.publish(next, nil, nil)
}

// KeepFullHistory reports whether compaction will retain its covered journal messages.
func (s *Archive) KeepFullHistory() bool { return s.keepFullHistory }

// SystemPromptOverride returns a snapshot of the archive's replacement instructions.
// Nil selects the built-in prompt. A pointer to an empty string clears the instructions.
func (s *Archive) SystemPromptOverride() *string {
	if s.systemPromptOverride == nil {
		return nil
	}
	return new(*s.systemPromptOverride)
}

// ConversationRules returns the AGENTS.md text captured when the archive opened.
func (s *Archive) ConversationRules() string { return s.conversationRules }

// SetKeepFullHistory saves the preference without changing the journal or pruning history.
func (s *Archive) SetKeepFullHistory(keep bool) error {
	if keep == s.keepFullHistory {
		return nil
	}
	next := *s
	next.keepFullHistory = keep
	return s.publish(next, nil, nil)
}

// Close releases the current archive lock.
func (s *Archive) Close() error { return s.file.Close() }
