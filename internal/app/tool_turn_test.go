package app

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"velvet/internal/api"

	"velvet/internal/acf"
	"velvet/internal/tools"

	tea "github.com/charmbracelet/bubbletea"
)

// runTools runs a noninteractive fixture with one cancellation scope for
// both the current tool and the remaining calls.
func runTools(ctx context.Context, dir string, calls []acf.ToolCall) []tools.Result {
	return (&toolBatch{calls: calls}).run(ctx, ctx, dir)
}

// TestReasoningSurvivesReopenAndCopy compares live and restored request items both
// during a tool exchange and after a completed response.
func TestReasoningSurvivesReopenAndCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.acf.zip")
	source := filepath.Join(dir, "sample")
	if err := os.WriteFile(source, []byte("original contents"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	item := api.ToolCall{ID: "read1", Name: "read_files", Arguments: `{"files":[{"path":"sample"}]}`}
	a := api.Reply{Reasoning: []json.RawMessage{raw(obj{"type": "reasoning", "encrypted_content": "test-reasoning"})}, Calls: []api.ToolCall{item}}
	calls, err := callsFrom(a.Calls)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.saveToolRound(a, calls, runTools(context.Background(), s.workingDir(), calls)); err != nil {
		t.Fatal(err)
	}
	live, err := s.inputFor()
	if err != nil || len(wireItems(t, live)) != 3 || !strings.Contains(savedJournal(t, path), "test-reasoning") {
		t.Fatalf("tool reasoning missing from the archive: %v", err)
	}
	intermediateFile := filepath.Join(dir, "after-tool.acf.zip")
	snapshot, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(intermediateFile, snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	intermediate, err := openSession(intermediateFile)
	if err != nil {
		t.Fatal(err)
	}
	restoredToolInput, err := intermediate.inputFor()
	intermediate.file.Close()
	if err != nil || string(raw(restoredToolInput)) != string(raw(live)) {
		t.Fatalf("tool continuation changed after reopening: %s, %v", raw(restoredToolInput), err)
	}

	final := api.Reply{Text: "done", Reasoning: []json.RawMessage{raw(obj{"type": "reasoning", "encrypted_content": "final-reasoning"})}}
	if err = s.assistantMessage(final); err != nil {
		t.Fatal(err)
	}
	if err = s.userMessage("next", nil); err != nil {
		t.Fatal(err)
	}
	live, err = s.inputFor()
	items := wireItems(t, live)
	if err != nil || len(items) != 6 || !strings.Contains(string(items[2]), "original contents") || !strings.Contains(string(items[3]), "final-reasoning") {
		t.Fatalf("incorrect live replay: %s, %v", raw(live), err)
	}
	s.file.Close()
	if err = os.Remove(source); err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(dir, "copy.acf.zip")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(copyPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path, copyPath} {
		reopened, err := openSession(path)
		if err != nil {
			t.Fatal(err)
		}
		restored, err := reopened.inputFor()
		reopened.file.Close()
		if err != nil || string(raw(restored)) != string(raw(live)) {
			t.Fatalf("reopen changed input: %s, %v", raw(restored), err)
		}
	}
}

// TestWriteToolReviewAndHistory checks approval, cancellation and persisted results for write tools.
func TestWriteToolReviewAndHistory(t *testing.T) {
	for name, args := range map[string]string{
		"run_commands": `{"commands":["echo ran >> marker; ls marker"`,
		"apply_patch":  `{"input":"*** Add File: marker\n+ran\n+"}`,
		"editor":       `{"path":"marker","new_text":"ran\n"}`,
	} {
		// Run the approval and persistence checks against an isolated project for each tool.
		t.Run(name, func(t *testing.T) {
			for _, approve := range []bool{false, true} {
				dir := t.TempDir()
				path := filepath.Join(dir, "chat.acf.zip")
				s, err := openSession(path)
				if err != nil {
					t.Fatal(err)
				}
				// Use a no-op cancellation hook because this fixture creates the pending batch directly.
				m := &ui{s: s, busy: true, cancel: func() {}, mode: "compatible", width: 90, height: 20}
				item := api.ToolCall{ID: "test-command", Name: name, Arguments: args}
				_, cmd := m.Update(chunk{done: true, a: api.Reply{Calls: []api.ToolCall{item}}})
				if cmd != nil || m.pending == nil || !strings.Contains(m.View(), "marker") {
					t.Fatal("missing command review")
				}
				// The command preview renders only after the arguments have been repaired.
				if name == "run_commands" && (!strings.Contains(m.View(), "$ echo ran >> marker; ls marker") ||
					m.pending.calls[0].Function.Arguments != `{"commands":["echo ran >> marker; ls marker"]}`) {
					t.Fatal("approval did not show the repaired command")
				}
				marker := filepath.Join(dir, "marker")
				if _, err = os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("executed before review")
				}
				if approve {
					_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyF5})
					msg := cmd()
					m.stopped = true // Stop after recording the round, before another provider request.
					m.Update(msg)
				} else {
					m.Update(tea.KeyMsg{Type: tea.KeyEsc})
				}
				s.file.Close()
				s, err = openSession(path)
				if err != nil {
					t.Fatal(err)
				}
				if len(s.turns) != 2 || len(s.turns[1].Results) != 1 || s.turns[1].Results[0].CallID != "test-command" {
					t.Fatal("missing stored tool output")
				}
				b, err := os.ReadFile(marker)
				if approve && (err != nil || string(b) != "ran\n" || !strings.Contains(s.turns[1].Results[0].Content, "marker")) {
					t.Fatal("command outcome or replay incorrect")
				}
				if !approve && (!os.IsNotExist(err) || !strings.Contains(s.turns[1].Results[0].Content, "declined")) {
					t.Fatal("declined command executed")
				}
				s.file.Close()
			}
		})
	}
}

// A mixed batch must be reviewed before its first call, even if that call alone is allowed.
func TestBatchApprovalModes(t *testing.T) {
	for _, tc := range []struct {
		names     []string
		ask, auto bool
	}{
		{[]string{"ask_question"}, false, false},
		{[]string{"read_files", "search_codebase", "fetch_web_content"}, true, false},
		{[]string{"read_files", "run_commands"}, true, true},
		{[]string{"editor"}, true, true}, {[]string{"apply_patch"}, true, true},
		{[]string{"unknown"}, true, true},
	} {
		var calls []acf.ToolCall
		for _, name := range tc.names {
			calls = append(calls, acf.ToolCall{Function: acf.Function{Name: name}})
		}
		if approvalMode("").needsReview(calls, nil) != tc.ask || approveByPolicy.needsReview(calls, nil) != tc.auto || approveAll.needsReview(calls, nil) {
			t.Fatal(tc.names)
		}
	}
}

// savedJournal reads the stored JSONL directly so tests can assert what survives a process restart.
func savedJournal(t *testing.T, path string) string {
	t.Helper()
	z, e := zip.OpenReader(path)
	if e != nil {
		t.Fatal(e)
	}
	defer z.Close()
	b, e := fs.ReadFile(&z.Reader, "conversation.jsonl")
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

// TestInvalidToolCallAfterReview checks the complete approval and dispatch path
// for truncated arguments and for a tool name outside the registry.
func TestInvalidToolCallAfterReview(t *testing.T) {
	for _, scenario := range []struct{ name, tool, args, wantError string }{
		{"truncated argument", "run_commands", `{"commands":["echo unintended > marker`, "unexpected end of JSON input"},
		{"unknown tool", "unregistered", `{"commands":["echo unintended > marker"]}`, "unknown tool unregistered"},
	} {
		// Execute each approved batch in an isolated folder with a real ACF archive.
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "invalid-call.acf.zip")
			s, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.file.Close()
			// The fixture injects a completed model answer in place of an active stream.
			m := &ui{s: s, busy: true, cancel: func() {}, mode: "compatible", width: 90, height: 20}
			item := api.ToolCall{ID: "invalid", Name: scenario.tool, Arguments: scenario.args}
			_, cmd := m.Update(chunk{done: true, a: api.Reply{Calls: []api.ToolCall{item}}})
			if cmd != nil || m.pending == nil || m.pending.calls[0].Function.Arguments != scenario.args {
				t.Fatal("invalid arguments did not reach approval in their original form")
			}
			_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyF5})
			if cmd == nil {
				t.Fatal("approval did not start dispatch")
			}
			// Record the tool result without sending it to an external model.
			result := cmd()
			m.stopped = true
			m.Update(result)
			if m.fatal != nil || len(s.turns) != 2 || len(s.turns[1].Results) != 1 {
				t.Fatalf("dispatch did not store a tool result: %v", m.fatal)
			}
			out := s.turns[1].Results[0]
			if out.CallID != "invalid" || !strings.Contains(out.Content, "Error: "+scenario.wantError) ||
				!strings.Contains(savedJournal(t, path), scenario.wantError) {
				t.Fatalf("expected the linked dispatch error in ACF, got %+v", out)
			}
			if _, err := os.Stat(filepath.Join(s.workingDir(), "marker")); !os.IsNotExist(err) {
				t.Fatalf("invalid tool call affected the workspace: %v", err)
			}
		})
	}
}
