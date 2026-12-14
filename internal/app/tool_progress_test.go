package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"velvet/internal/acf"
	"velvet/internal/tools"

	tea "github.com/charmbracelet/bubbletea"
)

// toolServer requests a sequence of files, then checks the input to the final
// request. All model traffic stays on the test server.
func toolServer(t *testing.T, files []string, want string) string {
	t.Helper()
	var requests atomic.Int32
	// Generate distinct call IDs even when the same file is requested repeatedly.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"test","max_input_tokens":128000}]}`)
			return
		}
		i := int(requests.Add(1)) - 1
		if i < len(files) {
			fmt.Fprintf(w, "data: "+`{"type":"response.completed","response":{"output":[{"type":"function_call","call_id":"id%d","name":"read_files","arguments":"{\"files\":[{\"path\":\"%s\"}]}"}]}}`+"\n\n", i, files[i])
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), want) {
			t.Errorf("missing %q in continuation: %v", want, err)
		}
		fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}]}}`+"\n\n")
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// driveChat runs the same event chain as the UI until it finishes or needs input.
func driveChat(t *testing.T, m *ui, cmd tea.Cmd) {
	t.Helper()
	for cmd != nil {
		_, cmd = m.Update(cmd())
		if m.fatal != nil {
			t.Fatal(m.fatal)
		}
	}
}

// TestProductiveTools keeps nine successful batches moving without a manual retry.
func TestProductiveTools(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for i := 1; i <= 9; i++ {
		name := fmt.Sprintf("file%d", i)
		files = append(files, name)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(fmt.Sprintf("result-%d", i)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := openSession(filepath.Join(dir, "test.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	m := &ui{s: s, approvals: approveAll, model: "test", endpoint: toolServer(t, files, "result-9"), draft: []rune("read")}
	driveChat(t, m, m.send(false))
	if m.progress.iteration != 9 || s.turns[len(s.turns)-1].Content != "done" {
		t.Fatal(m.progress.iteration, m.status)
	}
}

// TestRepeatedCalls exercises automatic and interactive stops with real tool results.
func TestRepeatedCalls(t *testing.T) {
	for _, mode := range []approvalMode{approveAll, approveByPolicy} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok"), 0600); err != nil {
			t.Fatal(err)
		}
		s, err := openSession(filepath.Join(dir, "test.acf.zip"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.file.Close()
		m := &ui{s: s, approvals: mode, model: "test", endpoint: toolServer(t, []string{"a", "a", "a", "a", "a"}, "mistake_limit_reached: retry"), draft: []rune("read")}
		driveChat(t, m, m.send(false))
		if m.progress.repeats != 5 || !strings.Contains(s.turns[7].Content, "Detected 3 consecutive") {
			t.Fatal(m.status, m.progress)
		}
		if mode == approveAll {
			if m.question != nil || !strings.Contains(s.turns[len(s.turns)-1].Content, "Stopped after") {
				t.Fatal("full access should stop")
			}
			continue
		}
		if m.question == nil {
			t.Fatal("missing decision")
		}
		driveChat(t, m, m.questionKey(tea.KeyMsg{Type: tea.KeyEnter}))
		if s.turns[len(s.turns)-1].Content != "done" {
			t.Fatal(m.status)
		}
	}
}

// TestToolProgress checks recursive key normalization and independent error streaks.
func TestToolProgress(t *testing.T) {
	var p toolProgress
	// Sample the same object with reordered keys, then a different array.
	for i, args := range []string{`{"x":[{"a":1,"b":2}]}`, `{"x":[{"b":2, "a":1}]}`, `{"x":[{"a":1,"b":2}]}`, `{"x":[2,1]}`, `{"x":[1,2]}`} {
		call := acf.ToolCall{Function: acf.Function{Name: "test", Arguments: args}}
		notices, reason := p.observe(completedTools{batch: &toolBatch{calls: []acf.ToolCall{call}}, results: []tools.Result{{}}})
		if (len(notices) == 1) != (i == 2) || reason != "" || i >= 3 && p.repeats != 1 {
			t.Fatal(i, p)
		}
	}
	failed := tools.Execute(context.Background(), t.TempDir(), "unknown", "{}")
	mixed := completedTools{batch: &toolBatch{calls: []acf.ToolCall{{Function: acf.Function{Name: "a"}}, {Function: acf.Function{Name: "b"}}}}, results: []tools.Result{failed, failed}}
	for i := 1; i <= 6; i++ {
		// A mixed batch breaks the streak even when the successful output looks like an error.
		mixed.results[1] = failed
		if i == 3 {
			mixed.results[1] = tools.Result{Text: "Error: sample text"}
		}
		_, reason := p.observe(mixed)
		if (reason != "") != (i == 6) {
			t.Fatal(i, p, reason)
		}
	}
}

// TestMistakeRetry verifies that Esc stops before another request and Ctrl+R
// sends the saved decision with fresh counters.
func TestMistakeRetry(t *testing.T) {
	s, err := openSession(filepath.Join(t.TempDir(), "stop.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	m := &ui{s: s, model: "test", endpoint: toolServer(t, nil, "Stopped after 3/3"), progress: toolProgress{failures: 3, iteration: 3}}
	m.reviewProgress("failed")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if cmd != nil || m.busy || m.question != nil || len(s.turns) != 1 {
		t.Fatal("Esc did not stop at the decision")
	}
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
	driveChat(t, m, cmd)
	if m.progress != (toolProgress{}) || s.turns[len(s.turns)-1].Content != "done" {
		t.Fatal("retry retained the failure streak or failed to resume", m.status)
	}
}
