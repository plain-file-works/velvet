package acf

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"reflect"
	"testing"
)

// TestUnpairedTools checks both missing sides without imposing order or uniqueness.
func TestUnpairedTools(t *testing.T) {
	messages := []Message{
		{Results: []ToolResult{{CallID: "b"}, {CallID: "a"}, {CallID: "a"}, {CallID: "x", Name: "editor"}}},
		{Tools: []ToolCall{{ID: "a"}, {ID: "b"}, {ID: "b"}, {ID: "y", Function: Function{Name: "read_files"}}}},
	}
	want := []UnpairedTool{{Name: "editor", ID: "x", MissingCall: true}, {Name: "read_files", ID: "y"}}
	if got := UnpairedTools(messages); !reflect.DeepEqual(got, want) {
		t.Fatalf("unpaired blocks: %+v", got)
	}
}

// TestRepairActiveJournal verifies that only the reviewed blocks disappear
// and that an archived result cannot satisfy an active call.
func TestRepairActiveJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "repair.acf.zip")
	a, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	call := ToolCall{ID: "lost", Function: Function{Name: "read_files", Arguments: "{}"}}
	keep := call
	keep.ID = "keep"
	result := ToolResult{CallID: "keep", Name: "read_files", Content: "ok"}
	orphan := ToolResult{CallID: "other", Name: "read_files", Content: "orphan"}
	messages := []Message{
		{Role: "assistant", Content: "Keep me", Tools: []ToolCall{call, keep}, Reasoning: []json.RawMessage{raw("reason")}},
		{Role: "user", Results: []ToolResult{result, orphan}},
		{Role: "user", Results: []ToolResult{orphan}},
	}
	for _, m := range messages {
		a.appendMessage(NewRecord(m, "test"))
	}
	archived := &Archive{}
	archived.appendMessage(NewRecord(Message{Role: "user", Results: []ToolResult{{CallID: "lost", Name: "read_files"}}}, "test"))
	a.archived = archived.messages
	if err := a.publish(*a, nil, memberChanges{archivedManifest: ""}); err != nil {
		t.Fatal(err)
	}
	a.Close()
	var active []Message
	// Collect exactly the messages the application would send.
	a, err = OpenActive(path, func(e Event) { active = append(active, e.Message.Message) })
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var original messageEvent
	if err := json.Unmarshal(a.messages[0], &original); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveUnpaired(UnpairedTools(active)); err != nil {
		t.Fatal(err)
	}
	a.Close()
	active = nil
	a, err = OpenActive(path, func(e Event) { active = append(active, e.Message.Message) })
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	messages[0].Tools = []ToolCall{keep}
	messages[1].Results = []ToolResult{result}
	if !reflect.DeepEqual(active, messages[:2]) {
		t.Fatalf("after repair: %+v", active)
	}
	var saved messageEvent
	if err := json.Unmarshal(a.messages[0], &saved); err != nil || saved.ID != original.ID || saved.EventID != original.EventID {
		t.Fatal("record identity changed", err)
	}
	z, err := archive(a.file)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(z, archivedManifest)
	if err != nil || !bytes.Equal(data, append(archived.messages[0], '\n')) {
		t.Fatal("archive changed", err)
	}
}
