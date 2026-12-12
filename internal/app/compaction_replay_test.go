package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
	"velvet/internal/api"

	tea "github.com/charmbracelet/bubbletea"
)

// TestEditedCopyCompaction follows the on-disk conversation through three independent opens.
func TestEditedCopyCompaction(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "original.acf.zip")
	copyPath := filepath.Join(dir, "copy.acf.zip")
	// check stops the scenario at the operation that failed, before later assertions depend on it.
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// open restores both journals through the same startup path as the chat.
	open := func(path string) *session {
		t.Helper()
		s, err := openSession(path)
		check(err)
		m := ui{s: s}
		if load := m.Init(); load != nil {
			m.Update(load())
			if m.status != "" {
				t.Fatal(m.status)
			}
		}
		return s
	}
	// read snapshots the complete archive bytes for copy and immutability checks.
	read := func(path string) []byte { t.Helper(); b, err := os.ReadFile(path); check(err); return b }
	// history reads the offline transcript directly to verify the split.
	history := func(path string) string {
		t.Helper()
		z, err := zip.OpenReader(path)
		check(err)
		defer z.Close()
		data, err := fs.ReadFile(&z.Reader, "archive.jsonl")
		check(err)
		return string(data)
	}
	const removed = "DISCARDED-4721"
	const retained = "RETAINED-9153"
	s := open(original)
	check(s.file.SetKeepFullHistory(true))
	// message adds a plain turn to the active test archive.
	message := func(role, text string) { t.Helper(); check(s.message(role, text, "")) }
	// reasoning gives each tool batch distinct provider fields so the test can
	// detect what is redacted in the summary and what survives replay.
	reasoning := func(id string) json.RawMessage {
		return raw(obj{
			"type": "reasoning", "id": id + "-reasoning",
			"encrypted_content": "opaque-" + id,
			"summary":           []obj{{"type": "summary_text", "text": "private-thought-" + id}},
		})
	}
	// tool writes a fixture, performs a real file read, and stores its call and result together.
	tool := func(id, file, content string) {
		t.Helper()
		check(os.WriteFile(filepath.Join(dir, file), []byte(content), 0600))
		args := raw(obj{"files": []obj{{"path": file}}})
		a := api.Reply{Reasoning: []json.RawMessage{reasoning(id)}, Calls: []api.ToolCall{{ID: id, Name: "read_files", Arguments: string(args)}}}
		calls, err := callsFrom(a.Calls)
		check(err)
		results := runTools(context.Background(), s.projectDir(), calls)
		if len(results) != 1 || !strings.Contains(results[0].Text, strings.TrimSpace(strings.Split(content, "\n")[0])) {
			t.Fatal("read_files lost file content")
		}
		check(s.saveToolRound(a, calls, results))
	}
	message("user", "Read "+removed)
	tool("obsolete-call", removed+".txt", removed)
	message("assistant", "Recorded "+removed)
	message("user", "Read the full build log.")
	tool("build-call", "build.log", retained+"\n"+strings.Repeat("Compile and verify the entire test suite.\n", 840)+"END-OF-LOG")
	message("assistant", "Finished reading the build log.")
	message("user", "Read the recent note.")
	tool("recent-call", "note.txt", "recent note text")

	var requests [][]byte
	// Record each request and return a summary whose markers identify the history it received.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		requests = append(requests, b)
		var body struct{ Tools json.RawMessage }
		json.Unmarshal(b, &body)
		text := "Acknowledged."
		if body.Tools == nil {
			text = retained
			if bytes.Contains(b, []byte(removed)) || bytes.Contains(b, []byte("Previous summary:")) {
				text += " " + removed
			}
			if bytes.Contains(b, []byte("NEW-BUILD-DETAIL")) {
				text += " SECOND-SUMMARY"
			}
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", text)
	}))
	defer srv.Close()
	// continueChat checks the projected input and whether it needs an additional summary request.
	continueChat := func(expectRemoved, generateSummary bool) {
		t.Helper()
		requests = nil
		input, err := s.inputFor()
		check(err)
		state := requestContext{limit: 12000, window: s.compactWindow(), saveCompaction: s.saveCompaction}
		// Ignore deltas because this helper asserts against complete HTTP request bodies.
		a, err := respond(context.Background(), srv.URL, "test", "test", s.projectDir(), input, func(streamDelta) {}, &state)
		check(err)
		want := 1
		if generateSummary {
			want++
		}
		if len(requests) != want {
			t.Fatalf("got %d requests, want %d", len(requests), want)
		}
		for i, b := range requests {
			if bytes.Contains(b, []byte(removed)) != expectRemoved || !bytes.Contains(b, []byte(retained)) {
				t.Fatalf("wrong markers in request %d", i)
			}
		}
		if generateSummary {
			var summary struct {
				Tools json.RawMessage
				Input []struct{ Content string }
			}
			check(json.Unmarshal(requests[0], &summary))
			if summary.Tools != nil || len(summary.Input) != 1 || !strings.Contains(summary.Input[0].Content, "build.log") || !strings.Contains(summary.Input[0].Content, "[Tool result]") {
				t.Fatal("missing summarized tool round")
			}
			// The wire request represents covered reasoning with only the exact marker.
			prompt := summary.Input[0].Content
			if !strings.Contains(prompt, "[Bot thinking]: [redacted]") || strings.Contains(prompt, "private-thought-") || strings.Contains(prompt, "opaque-") {
				t.Fatal("summary request did not redact historical reasoning")
			}
			if !strings.Contains(prompt, "Compile and verify the entire test suite.") || !strings.Contains(prompt, "...[truncated ") || strings.Contains(prompt, "END-OF-LOG") {
				t.Fatal("summary request must contain the tool output prefix and truncation marker only")
			}
			// Count only the tool output between its label and its truncation marker.
			body, _, _ := strings.Cut(prompt, "\n...[truncated ")
			const label = "[Tool result]: "
			start := strings.LastIndex(body, label)
			if start < 0 || len(utf16.Encode([]rune(body[start+len(label):]))) != 2000 {
				t.Fatal("summary must keep exactly 2,000 UTF-16 units from a long tool result")
			}
		}
		var next struct {
			Input []json.RawMessage
		}
		check(json.Unmarshal(requests[len(requests)-1], &next))
		items := next.Input
		var handoff struct{ Role, Content string }
		if len(items) < 3 || json.Unmarshal(items[0], &handoff) != nil || handoff.Role != "user" || !strings.HasPrefix(handoff.Content, "Context summary:") {
			t.Fatal("missing summary in continuation")
		}
		var pending string
		pairs := 0
		replayedReasoning := false
		for _, p := range items {
			var v struct {
				Type, Output string
				CallID       string `json:"call_id"`
			}
			check(json.Unmarshal(p, &v))
			switch v.Type {
			case "reasoning":
				if replayedReasoning || !bytes.Equal(p, reasoning("recent-call")) {
					t.Fatal("continuation must replay only the retained native reasoning item")
				}
				replayedReasoning = true
			case "function_call":
				if !replayedReasoning || pending != "" || v.CallID != "recent-call" {
					t.Fatal("unexpected retained call")
				}
				pending = v.CallID
			case "function_call_output":
				if pending == "" || v.CallID != pending || !strings.Contains(v.Output, "recent note text") {
					t.Fatal("orphan or incorrect result")
				}
				pending = ""
				pairs++
			}
		}
		if pending != "" || pairs != 1 {
			t.Fatal("missing retained pair")
		}
		message("assistant", a.Text)
	}
	continueChat(true, true)
	// The summarized batch includes several input items but moves only
	// seven message records to the offline transcript.
	if s.summary == nil || s.summary.Covered != 0 ||
		strings.Count(history(original), `"type":"message"`) != 7 {
		t.Fatal("expected a leading summary and seven archived message entries")
	}
	// The live display must follow the committed journal, including the
	// boundary and the reasoning of a retained tool call.
	var sawBoundary, sawReasoning bool
	for i, line := range s.lines {
		if line.Role == "compaction" {
			sawBoundary = i+1 < len(s.lines) && s.lines[i+1].Text == "Finished reading the build log."
		}
		if line.Role == "reasoning" && line.Text == "private-thought-recent-call" {
			sawReasoning = true
		}
	}
	if !sawBoundary || !sawReasoning {
		t.Fatal("compaction did not place the summary at the cut or lost retained reasoning")
	}
	if strings.Contains(savedJournal(t, original), "END-OF-LOG") ||
		!strings.Contains(history(original), "END-OF-LOG") {
		t.Fatal("full tool output must move out of the active journal")
	}
	s.file.Close()
	before := read(original)
	check(os.WriteFile(copyPath, before, 0600))
	s = open(copyPath)
	// The saved handoff appears collapsed and opens from anywhere on its header row.
	m := ui{s: s, model: "test", width: 82, height: 30,
		profile: connectionConfig{MaxInputTokens: map[string]int{"test": 12000}},
	}
	if cmd := m.Init(); cmd != nil {
		t.Fatal("opening a chat with a configured limit should not query the catalog")
	}
	// The archive includes the latest assistant answer in addition to the previously projected input.
	var lastRequest struct{ Input []json.RawMessage }
	check(json.Unmarshal(requests[len(requests)-1], &lastRequest))
	want := api.EstimateJSON(wireBody(t, testChatRequest(t, m.model, s.projectDir()))) + api.EstimateJSON(raw(obj{"role": "assistant", "content": "Acknowledged."}))
	for _, item := range lastRequest.Input {
		want += api.EstimateJSON(item)
	}
	if m.estimate.tokens != want {
		t.Fatalf("opening the archive estimated %d tokens, want %d including the saved summary", m.estimate.tokens, want)
	}
	collapsed := m.View()
	if !strings.Contains(collapsed, "Context compacted") || strings.Contains(collapsed, "## Files") {
		t.Fatal("saved summary should open in the collapsed state")
	}
	for y, row := range strings.Split(collapsed, "\n") {
		if strings.Contains(row, "▸ Context compacted") {
			m.Update(tea.MouseMsg{Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, X: m.width - 4, Y: y})
			break
		}
	}
	if !strings.Contains(m.View(), "## Files") {
		t.Fatal("clicking the compaction row did not reveal its summary")
	}

	message("user", "Continue from the copy.")
	continueChat(true, false)
	s.file.Close()
	// Switching to a smaller model compacts the copy again using its saved summary.
	repeated := filepath.Join(dir, "repeated.acf.zip")
	check(os.WriteFile(repeated, before, 0600))
	s = open(repeated)
	message("user", "Keep the second build details.")
	message("assistant", strings.Repeat("NEW-BUILD-DETAIL ", 2000))
	m = ui{s: s, endpoint: srv.URL, mode: "Local", model: "wide",
		profile: connectionConfig{MaxInputTokens: map[string]int{"wide": 32000, "test": 12000}},
	}
	if cmd := m.Init(); cmd != nil || m.contextState.limit != 32000 || m.estimate.tokens < 10800 || m.estimate.tokens >= 28800 {
		t.Fatalf("fixture should fit the larger model and trigger compaction on the smaller one: %d estimated tokens", m.estimate.tokens)
	}
	m.model = "test"
	if cmd := m.Init(); cmd != nil || m.contextState.limit != 12000 {
		t.Fatal("model switch did not replace the active context limit")
	}
	requests = nil
	m.draft = []rune("Continue with both builds.")
	for cmd := m.send(false); m.busy && cmd != nil; {
		_, cmd = m.Update(cmd())
	}
	check(m.fatal)
	if m.status != "" || m.busy || m.contextState.previousEstimate >= 12000 {
		t.Fatalf("continuation did not fit the smaller model: %d estimated tokens, status %q", m.contextState.previousEstimate, m.status)
	}
	if len(requests) < 2 || s.summary == nil || s.summary.Covered != 0 {
		t.Fatal("second compaction did not save one leading summary")
	}
	storedHistory := history(repeated)
	if strings.Count(storedHistory, "END-OF-LOG") != 1 ||
		!strings.Contains(storedHistory, "Keep the second build details.") ||
		strings.Contains(storedHistory, `"type":"compaction"`) {
		t.Fatal("second compaction must extend the archive without duplicating messages or old summaries")
	}
	var fold struct {
		Model string
		Input []struct{ Content string }
	}
	check(json.Unmarshal(requests[0], &fold))
	if fold.Model != "test" || len(fold.Input) != 1 {
		t.Fatal("second summary did not go to the smaller model")
	}
	previous, fresh, found := strings.Cut(fold.Input[0].Content, "\n\nConversation:\n")
	if !found || !strings.Contains(previous, "Previous summary:\n"+retained) || strings.Contains(fresh, removed) || !strings.Contains(fresh, "Keep the second build details.") {
		t.Fatal("second compaction must receive the previous summary and the new prefix only")
	}
	if !bytes.Contains(requests[len(requests)-1], []byte("SECOND-SUMMARY")) {
		t.Fatal("continuation did not receive the second summary")
	}
	check(s.file.Close())
	// Edit one archived prompt and the active summary in the closed copy.
	// Only the latter edit should reach the model.
	zr, err := zip.OpenReader(copyPath)
	check(err)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		r, err := f.Open()
		check(err)
		data, err := io.ReadAll(r)
		check(err)
		check(r.Close())
		switch f.Name {
		case "archive.jsonl":
			if !bytes.Contains(data, []byte("Read "+removed)) {
				t.Fatal("missing covered user prompt")
			}
			data = bytes.Replace(data, []byte("Read "+removed), []byte("ARCHIVE-EDIT"), 1)
		case "conversation.jsonl":
			line, tail, found := bytes.Cut(data, []byte("\n"))
			if !found || !bytes.Contains(line, []byte(retained)) {
				t.Fatal("missing leading summary")
			}
			line = bytes.Replace(line, []byte(retained), []byte(retained+" ACTIVE-EDIT"), 1)
			data = bytes.Join([][]byte{line, tail}, []byte("\n"))
		}
		w, err := zw.CreateHeader(&f.FileHeader)
		check(err)
		_, err = w.Write(data)
		check(err)
	}
	check(zr.Close())
	check(zw.Close())
	check(os.WriteFile(copyPath, buf.Bytes(), 0600))
	s = open(copyPath)
	defer s.file.Close()
	if len(s.lines) == 0 || s.lines[0].Text != "ARCHIVE-EDIT" {
		t.Fatal("archived edit did not appear in the transcript")
	}
	message("user", "Continue after editing.")
	continueChat(true, false)
	if !bytes.Contains(requests[0], []byte("ACTIVE-EDIT")) || bytes.Contains(requests[0], []byte("ARCHIVE-EDIT")) {
		t.Fatal("only the active journal edit should reach the model")
	}
	if !bytes.Equal(before, read(original)) {
		t.Fatal("original archive changed")
	}
}
