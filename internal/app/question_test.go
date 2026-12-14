package app

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"velvet/internal/api"

	"velvet/internal/acf"
	"velvet/internal/tools"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// TestQuestionDelete edits only the custom response and keeps its cursor
// parked over the character that follows the deleted one.
func TestQuestionDelete(t *testing.T) {
	q := &questionScreen{Question: tui.Question{Options: []string{"First", "Second"}, Text: []rune("abc"), Pos: 1}}
	m := &ui{question: q}
	m.Update(tea.KeyMsg{Type: tea.KeyDelete})
	if string(q.Text) != "abc" {
		t.Fatal("delete changed the custom draft while a canned answer was selected")
	}
	q.Choice = len(q.Options)
	m.Update(tea.KeyMsg{Type: tea.KeyDelete})
	if string(q.Text) != "ac" || q.Pos != 1 {
		t.Fatalf("wrong forward delete: %q at %d", q.Text, q.Pos)
	}
}

// Exercise the same input, batch and archive path as a real tool request.
func TestQuestionRound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.acf.zip")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	// Release the test archive handle when the question test exits.
	defer func() {
		if s.file != nil {
			s.file.Close()
		}
	}()
	// Provide a no-op cancellation hook for the in-process UI fixture.
	m := &ui{s: s, cancel: func() {}, mode: "compatible", width: 80, height: 20, draft: []rune("draft")}
	var output []api.ToolCall
	for _, id := range []string{"a", "b", "c"} {
		output = append(output, api.ToolCall{ID: id, Name: "ask_question", Arguments: `{"question":"Which?","options":["First","Second"]}`})
	}
	_, cmd := m.Update(chunk{done: true, a: api.Reply{Calls: output}})
	for i := 0; i < 3; i++ {
		_, _ = m.Update(cmd())
		if m.question == nil || !strings.Contains(m.View(), "Which?") {
			t.Fatal("missing question")
		}
		switch i {
		case 0:
			m.Update(tea.KeyMsg{Type: tea.KeyDown})
		case 1:
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("  $& свой ответ  ")})
		case 2:
			_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			continue
		}
		_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	}
	// The third identical question adds a warning after all three results.
	m.endpoint = toolServer(t, nil, "Detected 3 consecutive")
	m.model = "test"
	driveChat(t, m, cmd)
	if m.question != nil || string(m.draft) != "draft" || m.stopped {
		t.Fatal("incorrect state after dismissal")
	}
	s.file.Close()
	s.file = nil
	s, err = openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	// All three answers occupy one result message in the same order as their calls.
	if len(s.turns) != 4 || !strings.Contains(s.turns[2].Content, "Detected 3 consecutive") || s.turns[1].Role != "user" || len(s.turns[1].Results) != 3 {
		t.Fatal("expected one user-role message with all results")
	}
	results := s.turns[1].Results
	if results[0].CallID != "a" || results[0].Content != "Second" || results[1].CallID != "b" || results[1].Content != "  $& свой ответ  " || results[2].CallID != "c" || !strings.Contains(results[2].Content, "The user did not answer") {
		t.Fatal("incorrect saved question results")
	}
}

// Cancellation must release the pending worker and skip the remainder of its batch.
func TestStopQuestion(t *testing.T) {
	m := &ui{s: &session{path: filepath.Join(t.TempDir(), "test.acf.zip")}}
	call := acf.ToolCall{Function: acf.Function{Name: "ask_question", Arguments: `{"question":"Q","options":["A","B"]}`}}
	cmd := m.startTools(&toolBatch{calls: []acf.ToolCall{call, call}})
	m.Update(cmd())
	_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	done := cmd().(completedTools)
	if !m.stopped || !strings.Contains(done.results[0].Text, "The user did not answer") || !strings.Contains(done.results[1].Text, "canceled") {
		t.Fatal(done.results)
	}
}

// Match the SDK's acceptance of attachment-only replies and rejection of invalid option counts.
func TestQuestionValidationAndAttachment(t *testing.T) {
	count := 0
	// Count requests that reach the question handler and simulate a reply containing only an attachment.
	ctx := tools.WithQuestionHandler(context.Background(), func(_ context.Context, q tools.Question) tools.Result {
		count++
		return tools.Result{Images: []tools.Image{{Path: "reply.png", MIME: "image/png", Data: []byte("test")}}}
	})
	for _, args := range []string{`{"question":"","options":["a","b"]}`, `{"question":"Q","options":["a"]}`, `{"question":"Q","options":["a",""]}`, `{"question":"Q","options":["a","b","c","d","e","f"]}`} {
		if !strings.HasPrefix(tools.Execute(ctx, "", "ask_question", args).Text, "Error:") {
			t.Fatal(args)
		}
	}
	r := tools.Execute(ctx, "", "ask_question", `{"question":"Q","options":["A","B"]}`)
	if count != 1 || len(r.Images) != 1 || r.Text != "" {
		t.Fatal(r)
	}
}

// A short question shares the screen with chat history; a long one keeps its actions visible.
func TestQuestionPanelLayout(t *testing.T) {
	q := &questionScreen{Question: tui.Question{Prompt: "Which file?", Options: []string{"First", "Second"}}}
	var cache tui.HistoryCache
	history := cache.Frame([]tui.Line{{Role: "assistant", Text: "Recent chat message"}}, "", false, 80, q.Lang)
	view := q.View(80, 20, history)
	rows := strings.Split(view, "\n")
	if len(rows) != 20 || !strings.Contains(rows[19], "submit") ||
		!strings.Contains(view, "Recent chat message") || !strings.Contains(view, "› First") {
		t.Fatalf("unexpected panel:\n%s", view)
	}
	q.Options[0] = strings.Repeat("more text ", 100)
	m := &ui{question: q}
	before := q.View(30, 12, tui.HistoryFrame{})
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelDown})
	after := q.View(30, 12, tui.HistoryFrame{})
	if before == after || !strings.Contains(strings.Split(after, "\n")[11], "submit") {
		t.Fatalf("question did not scroll with a fixed footer:\n%s", after)
	}
}
