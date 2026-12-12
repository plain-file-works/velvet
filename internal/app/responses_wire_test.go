package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"velvet/internal/acf"
	"velvet/internal/api"
)

// responsesWireFixture saves a portable turn that exercises text, images, reasoning and tools.
func responsesWireFixture(t *testing.T) *session {
	t.Helper()
	s, err := openSession(filepath.Join(t.TempDir(), "wire.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.file.Close() })
	image := acf.NewImage("image/png", 3)
	if err := s.userMessage("Inspect the image <here>.", []acf.Attachment{{Info: image, Data: []byte("img")}}); err != nil {
		t.Fatal(err)
	}
	call := acf.ToolCall{ID: "fixture-call", Function: acf.Function{Name: "read_files", Arguments: `{"files":[]}`}}
	if err := s.commitMessages([]acf.Record{
		acf.NewRecord(acf.Message{Role: "assistant", Content: "Checking…", Tools: []acf.ToolCall{call},
			Reasoning: []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"fixture-thinking"}`)}}, "fixture"),
		acf.NewRecord(acf.Message{Role: "user", Results: []acf.ToolResult{{CallID: call.ID, Name: call.Function.Name, Content: "file contents"}}}, ""),
	}, nil); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestResponsesWireBytes compares both request paths against bodies from the
// original Responses implementation. Fixed inputs keep the comparison byte-for-byte.
func TestResponsesWireBytes(t *testing.T) {
	for _, scenario := range []struct {
		name, connection string
		limit            int
		want             []string
	}{
		{name: "tool continuation", connection: "responses", limit: 128000, want: []string{"65924598b9cc7e127d327725f162945a6ce7ac6bf10cbd8afe55143bc683c790"}},
		{name: "compaction", connection: "responses", limit: 9000, want: []string{"e6999ebeb395898d5ef7abc51648729f3b4bb0b5f39aa64e57a215b55725646e", "3e2c11ab3cdc92d11a812e64a8b0aef8fb24443500dac7efab46ca44ee811dc8"}},
		{name: "subscription compaction", connection: "chatgpt", limit: 9000, want: []string{"bc2695663ceb6b278a836bd82ad3557189cf57b0a484e53bbaf6a628ba3acccf", "3e2c11ab3cdc92d11a812e64a8b0aef8fb24443500dac7efab46ca44ee811dc8"}},
	} {
		// Give each route a separate server so captured requests stay in send order.
		t.Run(scenario.name, func(t *testing.T) {
			var bodies []string
			var capture sync.Mutex
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					http.Error(w, "read fixture request", http.StatusBadRequest)
					return
				}
				hash := sha256.Sum256(body)
				capture.Lock()
				bodies = append(bodies, hex.EncodeToString(hash[:]))
				capture.Unlock()
				completeCompactionResponse(w, "Fixture summary.", 0)
			}))
			defer server.Close()
			s := responsesWireFixture(t)
			input, err := s.inputFor()
			if err != nil {
				t.Fatal(err)
			}
			if scenario.limit < 128000 {
				input = compactionUserInput(strings.Repeat("old content with details ", 900), "Continue.")
			}
			override := "Fixture instructions."
			state := requestContext{limit: scenario.limit, systemPromptOverride: &override,
				profile: connectionConfig{Type: scenario.connection, ReasoningEffort: map[string]string{"fixture": "low"}}}
			if _, err := respond(t.Context(), server.URL, "", "fixture", s.projectDir(), input, func(streamDelta) {}, &state); err != nil {
				t.Fatal(err)
			}
			capture.Lock()
			defer capture.Unlock()
			if !slices.Equal(bodies, scenario.want) {
				t.Fatalf("request hashes differ: got %q, want %q", bodies, scenario.want)
			}
		})
	}
}

// wireBody encodes a request through the same adapter as the application.
func wireBody(t *testing.T, request api.Request) json.RawMessage {
	t.Helper()
	body, err := modelAdapter("responses", "", "").Encode(request)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// wireItems reads the Responses input items for assertions against the actual JSON shape.
func wireItems(t *testing.T, messages []api.Message) []json.RawMessage {
	t.Helper()
	var body struct{ Input []json.RawMessage }
	if err := json.Unmarshal(wireBody(t, api.Request{Messages: messages}), &body); err != nil {
		t.Fatal(err)
	}
	return body.Input
}
