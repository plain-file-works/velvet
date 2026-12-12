package acf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestConversationHasNoID checks that reopening a new archive does not introduce a conversation
// identity or creation-time metadata file.
func TestConversationHasNoID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	z, err := archive(s.file)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range z.File {
		if f.Name == "meta/created_at" || f.Name == "meta/id" || f.Name == "conversation.ocf.json" {
			t.Fatal(f.Name)
		}
	}
	if _, err = z.Open(manifest); err != nil {
		t.Fatal(err)
	}
}

// Both text and multipart records expose the speaker and content before any journal metadata.
func TestMessageFieldOrder(t *testing.T) {
	for _, images := range [][]string{nil, {"image-id"}} {
		s := &Archive{}
		s.appendMessage(Record{Message: Message{Role: "user", Content: "hello", Images: images}})
		if !strings.HasPrefix(string(s.messages[0]), `{"message":{"role":"user","content":`) {
			t.Fatal("message fields are out of order")
		}
	}
}

// TestToolCallWireFormat checks the archived call block and its original provider identity.
func TestToolCallWireFormat(t *testing.T) {
	m := Message{Role: "assistant", Tools: []ToolCall{{ID: "call", Function: Function{Name: "read_files", Arguments: "{}"}}}}
	want := `{"role":"assistant","content":[{"type":"tool_use","id":"call","name":"read_files","input":{}}]}`
	if got := string(raw(m)); got != want {
		t.Fatalf("encoded message = %s", got)
	}
}

// TestInterruptionAfterToolResults keeps the annotation linked to the human prompt.
func TestInterruptionAfterToolResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	prompt := NewRecord(Message{Role: "user", Content: "Read a file."}, "")
	call := ToolCall{ID: "call", Function: Function{Name: "read_files", Arguments: "{}"}}
	assistant := NewRecord(Message{Role: "assistant", Tools: []ToolCall{call}}, "")
	result := NewRecord(Message{Role: "user", Results: []ToolResult{{CallID: call.ID, Name: call.Function.Name, Content: "draft"}}}, "")
	if err := a.Commit([]Record{prompt, assistant, result}, nil); err != nil {
		a.Close()
		t.Fatal(err)
	}
	if err := a.SaveInterruption("Still working"); err != nil {
		a.Close()
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a, err = Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.lastUserID != prompt.ID || len(a.messages) != 4 || !strings.Contains(string(a.messages[3]), `"message_id":"`+prompt.ID+`"`) {
		t.Fatal("tool results displaced the prompt associated with the interruption")
	}
}

// TestCommitAfterFailedReplacement checks that a failed publication discards
// staged events and metadata while keeping the previous interruption intact.
func TestCommitAfterFailedReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Commit([]Record{NewRecord(Message{Role: "user", Content: "question"}, "")}, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveInterruption("partial"); err != nil {
		t.Fatal(err)
	}
	moved := path + ".moved"
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := a.Commit([]Record{NewRecord(Message{Role: "assistant", Content: "failed"}, "")}, nil); err == nil {
		t.Fatal("expected save to fail after move")
	}
	// Metadata writes must also leave the open archive unchanged if its path moved.
	if err := a.SetWorkingDir("new-project"); err == nil || a.WorkingDir() != "" {
		t.Fatalf("failed replacement adopted working directory %q: %v", a.WorkingDir(), err)
	}
	if err := os.Rename(moved, path); err != nil {
		t.Fatal(err)
	}
	if err := a.SaveInterruption("partial again"); err != nil {
		t.Fatal(err)
	}
	if len(a.messages) != 3 || !strings.Contains(string(a.messages[1]), "partial") || !strings.Contains(string(a.messages[2]), "partial again") {
		t.Fatalf("unexpected journal: %s", a.messages)
	}
}

// TestReplacementKeepsLockAndSnapshot checks that saving hands off the writer
// lock while a separately opened reader can still read the previous ZIP.
func TestReplacementKeepsLockAndSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot.acf.zip")
	writer, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { writer.Close() })
	// checkWriterLock detects loss of the exclusive lock on either side of publication.
	checkWriterLock := func() {
		t.Helper()
		other, err := Open(path, nil)
		if err == nil {
			other.Close()
			t.Fatal("a second writer acquired the archive")
		}
		if !strings.Contains(err.Error(), "session is busy:") {
			t.Fatalf("second writer did not reach the lock: %v", err)
		}
	}
	checkWriterLock()
	reader, err := ReadActive(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := writer.Commit([]Record{NewRecord(Message{Role: "user", Content: "new snapshot"}, "")}, nil); err != nil {
		t.Fatal(err)
	}
	checkWriterLock()
	// Read the old descriptor again to exercise the Windows rename with an open reader.
	z, err := archive(reader.file)
	if err != nil {
		t.Fatal(err)
	}
	previous, err := readJournal(z, manifest)
	if err != nil || len(previous) != 0 {
		t.Fatalf("previous snapshot changed: %s, %v", previous, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(reopened.messages) != 1 || !strings.Contains(string(reopened.messages[0]), "new snapshot") {
		t.Fatalf("reopened archive did not contain the new snapshot: %s", reopened.messages)
	}
}
