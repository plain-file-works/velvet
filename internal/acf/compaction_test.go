package acf

import (
	"archive/zip"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testSummary creates a compact checkpoint with a known boundary and user text.
func testSummary(covered int, text string) Compaction {
	return Compaction{Covered: covered, Message: raw(map[string]string{"role": "user", "content": text})}
}

// TestRemoveArchiveWithItsResources checks that a user can delete the archived
// journal and its directory while keeping the active context and attachment.
func TestRemoveArchiveWithItsResources(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(filepath.Join(dir, "chat.acf.zip"), nil)
	// check stops at the operation that failed instead of using a partial ZIP.
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(err)
	defer a.Close()
	check(a.SetKeepFullHistory(true))
	old := NewImage("image/png", 3)
	oldResult := NewImage("image/png", 3)
	active := NewImage("image/png", 3)
	check(a.Commit([]Record{
		NewRecord(Message{Role: "user", Content: "old prompt", Images: []string{old.ID}}, ""),
		NewRecord(Message{Role: "assistant", Tools: []ToolCall{{ID: "old-call", Function: Function{Name: "example", Arguments: "{}"}}}}, ""),
		NewRecord(Message{Role: "user", Results: []ToolResult{{CallID: "old-call", Name: "example", Images: []string{oldResult.ID}}}}, ""),
		NewRecord(Message{Role: "user", Content: "retained prompt", Images: []string{active.ID}}, ""),
	}, []Attachment{{old, []byte("old")}, {oldResult, []byte("out")}, {active, []byte("new")}}))
	// The first two declarations are about to move to the archived journal.
	declarations := a.messages[:2]
	_, _, err = a.CommitCompaction(testSummary(3, "summary"))
	check(err)
	z, err := archive(a.file)
	check(err)
	archived, err := fs.ReadFile(z, archivedManifest)
	check(err)
	// Both user images and images in tool results follow their covered messages.
	for i, attachment := range []Attachment{{old, []byte("old")}, {oldResult, []byte("out")}} {
		original := conversationResources + attachment.Info.ID + ".png"
		moved := archiveResources + attachment.Info.ID + ".png"
		contents, err := fs.ReadFile(z, moved)
		if err != nil || !bytes.Equal(contents, attachment.Data) {
			t.Fatalf("archived attachment moved incorrectly: %v", err)
		}
		if bytes.Contains(declarations[i], []byte(`"path":`)) || !bytes.Contains(archived, declarations[i]) {
			t.Fatal("archiving should preserve the path-free resource declaration")
		}
		if _, err := fs.ReadFile(z, original); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("original attachment remains in conversation: %v", err)
		}
	}
	if data, err := fs.ReadFile(z, conversationResources+active.ID+".png"); err != nil || string(data) != "new" {
		t.Fatalf("active attachment has the wrong path or contents: %q, %v", data, err)
	}
	journal, err := fs.ReadFile(z, manifest)
	check(err)

	// Simulate deletion from a closed ZIP in a file manager. Copy all other
	// entries unchanged, including the active attachment and retention setting.
	cleanedPath := filepath.Join(dir, "cleaned.acf.zip")
	cleaned, err := os.Create(cleanedPath)
	check(err)
	defer cleaned.Close()
	w := zip.NewWriter(cleaned)
	for _, member := range z.File {
		if member.Name != archivedManifest && !strings.HasPrefix(member.Name, archiveResources) {
			check(w.Copy(member))
		}
	}
	check(w.Close())
	check(cleaned.Close())
	var events []Event
	// collect records the replay sequence and its attachment declarations.
	collect := func(event Event) { events = append(events, event) }
	reopened, err := Open(cleanedPath, collect)
	check(err)
	defer reopened.Close()
	if len(events) != 3 || events[0].Compaction == nil || events[1].Resource == nil || events[2].Message == nil ||
		events[2].Message.Message.Content != "retained prompt" || !reopened.KeepFullHistory() {
		t.Fatalf("deleting the archive changed the active history: %+v", events)
	}
	if data, err := reopened.ReadImage(*events[1].Resource); err != nil || string(data) != "new" {
		t.Fatalf("active attachment changed: %q, %v", data, err)
	}
	z, err = archive(reopened.file)
	check(err)
	if data, err := fs.ReadFile(z, manifest); err != nil || !bytes.Equal(data, journal) {
		t.Fatalf("active journal changed: %v", err)
	}
	// A later cut starts a fresh archive when full history is still enabled.
	check(reopened.Commit([]Record{NewRecord(Message{Role: "user", Content: "next prompt"}, "")}, nil))
	_, _, err = reopened.CommitCompaction(testSummary(1, "new summary"))
	check(err)
	z, err = archive(reopened.file)
	check(err)
	if data, err := fs.ReadFile(z, archiveResources+active.ID+".png"); err != nil || string(data) != "new" {
		t.Fatalf("next cut did not start a new archive: %q, %v", data, err)
	}
}

// TestCompactionPrunesCoveredResources verifies the new leading summary and
// preserves resources shared with retained text or nested tool results.
func TestCompactionPrunesCoveredResources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Close whichever descriptor the case owns after reopening.
	defer func() { a.Close() }()
	old := NewImage("image/png", 3)
	oldTool := NewImage("image/png", 3)
	shared := NewImage("image/png", 3)
	recent := NewImage("image/png", 3)
	attachments := []Attachment{{old, []byte("old")}, {oldTool, []byte("out")}, {shared, []byte("one")}, {recent, []byte("two")}}
	records := []Record{
		NewRecord(Message{Role: "user", Content: "covered", Images: []string{old.ID, shared.ID}}, ""),
		NewRecord(Message{Role: "assistant", Tools: []ToolCall{{ID: "old-tool", Function: Function{Name: "example", Arguments: "{}"}}}}, ""),
		NewRecord(Message{Role: "user", Results: []ToolResult{{CallID: "old-tool", Name: "example", Images: []string{oldTool.ID}}}}, ""),
		NewRecord(Message{Role: "user", Content: "retained", Images: []string{shared.ID}}, ""),
		NewRecord(Message{Role: "assistant", Tools: []ToolCall{{ID: "tool", Function: Function{Name: "example", Arguments: "{}"}}}}, ""),
		NewRecord(Message{Role: "user", Results: []ToolResult{{CallID: "tool", Name: "example", Images: []string{recent.ID}}}}, ""),
	}
	if err := a.Commit(records, attachments); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// A malformed replacement must leave the original messages and attachments intact.
	invalid := Compaction{Covered: 3, Message: raw(map[string]string{"role": "user", "content": ""})}
	if visible, removed, err := a.CommitCompaction(invalid); err == nil || visible || removed != 0 {
		t.Fatal("invalid summary replaced the archive")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("failed compaction changed the archive: %v", err)
	}
	if visible, removed, err := a.CommitCompaction(testSummary(3, "summary")); err != nil || !visible || removed != 3 {
		t.Fatalf("compaction was not published: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	// Observe real journal replay rather than inferring retention from the UI.
	var events []Event
	reopened, err := Open(path, func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	a = reopened
	if len(events) != 6 || events[0].Compaction == nil || events[0].Compaction.Covered != 0 ||
		events[1].Resource == nil || events[1].Resource.ID != shared.ID ||
		events[2].Resource == nil || events[2].Resource.ID != recent.ID ||
		events[3].Message == nil || events[3].Message.ID != records[3].ID ||
		events[5].Message == nil || events[5].Message.ID != records[5].ID {
		t.Fatalf("unexpected pruned journal sequence: %+v", events)
	}
	z, err := archive(a.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, attachment := range attachments[:2] {
		if _, err := fs.ReadFile(z, attachment.Info.memberName()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("covered-only image remains in the archive: %v", err)
		}
	}
	for _, attachment := range attachments[2:] {
		got, err := a.ReadImage(attachment.Info)
		if err != nil || !bytes.Equal(got, attachment.Data) {
			t.Fatalf("retained image changed or disappeared: %v", err)
		}
	}
}

// TestLeadingSummaryCanAnchorInterruption covers a long first turn whose
// human prompt was summarized before the newest assistant continuation.
func TestLeadingSummaryCanAnchorInterruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Commit([]Record{
		NewRecord(Message{Role: "user", Content: "old prompt"}, ""),
		NewRecord(Message{Role: "assistant", Content: "retained response"}, ""),
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.CommitCompaction(testSummary(1, "summary")); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveInterruption("interrupted continuation"); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	var interrupted string
	// Reopening must accept the summary as the interruption's anchor.
	reopened, err := Open(path, func(e Event) {
		if e.Interrupted != "" {
			interrupted = e.Interrupted
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if interrupted != "interrupted continuation" {
		t.Fatalf("interruption = %q", interrupted)
	}
}

// TestKeepFullHistoryPreference verifies the summary position after a reopen
// and that switching off retention only affects future compaction.
func TestKeepFullHistoryPreference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.Close() }()
	if a.KeepFullHistory() {
		t.Fatal("new archive opted in to full history")
	}
	if err := a.SetKeepFullHistory(true); err != nil {
		t.Fatal(err)
	}
	records := []Record{
		NewRecord(Message{Role: "user", Content: "old original"}, ""),
		NewRecord(Message{Role: "user", Content: "recent original"}, ""),
	}
	if err := a.Commit(records, nil); err != nil {
		t.Fatal(err)
	}
	if visible, removed, err := a.CommitCompaction(testSummary(1, "first summary")); err != nil || !visible || removed != 1 {
		t.Fatalf("compaction did not publish a summary with full history: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	a = reopened
	if !a.KeepFullHistory() || len(a.messages) != 2 || len(a.archived) != 1 ||
		!strings.Contains(string(a.archived[0]), "old original") ||
		!strings.Contains(string(a.messages[0]), "first summary") ||
		!strings.Contains(string(a.messages[1]), "recent original") {
		t.Fatal("reopening did not restore both journals and the retention preference")
	}
	z, err := archive(a.file)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := fs.ReadFile(z, keepFullHistoryEntry); err != nil || string(data) != "true" {
		t.Fatalf("keep preference has wrong ZIP encoding: %q, %v", data, err)
	}
	if err := a.SetKeepFullHistory(false); err != nil {
		t.Fatal(err)
	}
	if len(a.messages) != 2 || len(a.archived) != 1 {
		t.Fatal("changing the setting pruned the current journal")
	}
	if err := a.Commit([]Record{NewRecord(Message{Role: "user", Content: "next prompt"}, "")}, nil); err != nil {
		t.Fatal(err)
	}
	if visible, removed, err := a.CommitCompaction(testSummary(1, "new summary")); err != nil || !visible || removed != 1 {
		t.Fatalf("compaction did not publish a pruned journal: %v", err)
	}
	if len(a.messages) != 2 || !strings.Contains(string(a.messages[0]), "new summary") || !strings.Contains(string(a.messages[1]), "next prompt") {
		t.Fatal("next compaction did not replace the covered history")
	}
	z, err = archive(a.file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(z, keepFullHistoryEntry); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("disabled preference remained in the ZIP: %v", err)
	}
	if _, err := fs.ReadFile(z, archivedManifest); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pruned journal remained in the ZIP: %v", err)
	}
}
