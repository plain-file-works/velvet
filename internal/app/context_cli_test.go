package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/compaction"
)

// TestContextMatchesSentRequest compares bytes rather than parsed fields so
// export and the live transport stay identical for the same ACF snapshot.
func TestContextMatchesSentRequest(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.acf.zip")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	// Rules come from the selected project even when the archive lives elsewhere.
	workingDir := t.TempDir()
	if err := s.setWorkingDir(workingDir); err != nil {
		t.Fatal(err)
	}
	rulesPath := filepath.Join(workingDir, "AGENTS.md")
	if err := os.WriteFile(rulesPath, []byte("Original project rules."), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.file.SetKeepFullHistory(true); err != nil {
		t.Fatal(err)
	}
	if err := s.message("user", "ARCHIVED-ONLY old question", ""); err != nil {
		t.Fatal(err)
	}
	image := acf.NewImage("image/png", 3)
	if err := s.userMessage("Inspect the attachment.", []acf.Attachment{{Info: image, Data: []byte("img")}}); err != nil {
		t.Fatal(err)
	}
	summary := compaction.Summary("Context summary:\n\nSaved summary.")
	if _, err := s.saveCompaction(compaction.Checkpoint{Covered: 1, Replacement: []api.Message{summary}}); err != nil {
		t.Fatal(err)
	}
	call := acf.ToolCall{ID: "call_1", Function: acf.Function{Name: "read_files", Arguments: `{"files":[]}`}}
	if err := s.commitMessages([]acf.Record{
		acf.NewRecord(acf.Message{Role: "assistant", Tools: []acf.ToolCall{call},
			Reasoning: []json.RawMessage{raw(obj{"type": "reasoning", "encrypted_content": "saved-reasoning"})}}, "test"),
		acf.NewRecord(acf.Message{Role: "user", Results: []acf.ToolResult{{CallID: call.ID, Name: call.Function.Name, Content: "saved result"}}}, ""),
	}, nil); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Use a missing credential file to ensure export does not load keys.
	profile := connectionConfig{Name: "Test", Type: "responses", Model: "test", KeyFile: "missing.key",
		MaxInputTokens: map[string]int{"test": 128000}, ReasoningEffort: map[string]string{"test": "low"}}
	cfg := config{Active: profile.Name, Connections: []connectionConfig{profile}}
	var exported bytes.Buffer
	if err := writeContext(&exported, path, dir, cfg); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("export changed the archive: %v", err)
	}
	if bytes.Contains(exported.Bytes(), []byte("ARCHIVED-ONLY")) {
		t.Fatal("archive.jsonl entered the request")
	}
	for _, fragment := range []string{"Saved summary.", "data:image/png;base64,aW1n", "saved-reasoning", "saved result", `"reasoning":{"effort":"low"}`, `## Workspace AGENTS.md\nOriginal project rules.`} {
		if !strings.Contains(exported.String(), fragment) {
			t.Fatalf("export omitted %s", fragment)
		}
	}

	// Capture the HTTP body produced by the normal sender after export.
	sent := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		sent <- body
		completeCompactionResponse(w, "Done.", 0)
	}))
	defer server.Close()
	input, err := s.inputFor()
	if err != nil {
		t.Fatal(err)
	}
	state := requestContext{profile: profile, limit: profile.MaxInputTokens[profile.Model], window: s.compactWindow()}
	// discard ignores the streamed answer because this test checks the request only.
	discard := func(streamDelta) {}
	if _, err := respond(t.Context(), server.URL, "", profile.Model, s.workingDir(), input, discard, &state); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(exported.Bytes(), <-sent) {
		t.Fatal("exported bytes differ from the HTTP request body")
	}
	// A tool can edit AGENTS.md. Automatic follow-ups still use the turn's prompt.
	if err := os.WriteFile(rulesPath, []byte("Revised project rules."), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := respond(t.Context(), server.URL, "", profile.Model, s.workingDir(), input, discard, &state); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(exported.Bytes(), <-sent) {
		t.Fatal("follow-up did not keep the original rules")
	}
	exported.Reset()
	if err := writeContext(&exported, path, dir, cfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(exported.String(), `## Workspace AGENTS.md\nRevised project rules.`) {
		t.Fatal("the next context export did not pick up the edited rules")
	}
}

// TestContextCompactionLimit checks that the local limit gates export and that
// missing limits permit an offline projection using the saved OAuth model.
func TestContextCompactionLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.acf.zip")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	// The large earlier turn can be summarized while preserving the latest prompt.
	if err := s.message("user", strings.Repeat("old text ", 12000), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.message("user", "Continue.", ""); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oauth.json"), raw(account{Model: "saved-oauth-model"}), 0600); err != nil {
		t.Fatal(err)
	}
	profile := connectionConfig{Name: "Test", Type: "chatgpt", MaxInputTokens: map[string]int{"saved-oauth-model": 32000}}
	cfg := config{Active: profile.Name, Connections: []connectionConfig{profile}}
	var out bytes.Buffer
	if err := writeContext(&out, path, dir, cfg); err == nil ||
		!strings.Contains(err.Error(), "context compaction is required") || out.Len() != 0 {
		t.Fatalf("expected compaction error with empty output, got %v (%d bytes)", err, out.Len())
	}

	cfg.Connections[0].MaxInputTokens = nil
	if err := writeContext(&out, path, dir, cfg); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(out.Bytes()) || !strings.Contains(out.String(), `"model":"saved-oauth-model"`) ||
		!strings.Contains(out.String(), `"content":"Continue."`) {
		t.Fatal("export without a local limit lost the configured model or active input")
	}

	missing := filepath.Join(dir, "missing.acf.zip")
	if err := writeContext(io.Discard, missing, dir, cfg); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("export should reject a missing archive: %v", err)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("export created a missing archive")
	}
}
