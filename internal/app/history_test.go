package app

import (
	"strings"
	"testing"

	"velvet/internal/acf"
	"velvet/internal/tui"

	tea "github.com/charmbracelet/bubbletea"
)

// Compact mode hides successful payloads but retains per-file failures in mixed results.
func TestTranscriptToggle(t *testing.T) {
	s := &session{}
	s.record(acf.Record{Message: acf.Message{Role: "assistant", Tools: []acf.ToolCall{{ID: "r", Function: acf.Function{Name: "read_files", Arguments: `{"files":[{"path":"example"}]}`}}}}})
	s.record(acf.Record{Message: acf.Message{Role: "user", Results: []acf.ToolResult{{CallID: "r", Name: "read_files", Content: `[{"query":"example","result":"private payload","success":true},{"query":"missing","error":"file not found","success":false}]`}}}})
	m := ui{s: s, width: 100, height: 24, draft: []rune("draft"), pos: 5}
	compact := m.View()
	if !strings.Contains(compact, "read_files") || !strings.Contains(compact, "file not found") || strings.Contains(compact, "private payload") {
		t.Fatal(compact)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	full := m.View()
	if !strings.Contains(full, "private payload") || !strings.Contains(full, `{"files"`) || !strings.Contains(full, "draft") {
		t.Fatal(full)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	if m.View() != compact {
		t.Fatal("compact view was not restored")
	}
}

// Explicit and automatic line breaks share a margin without consuming code indentation.
func TestCompactMessageMargin(t *testing.T) {
	got := strings.Join(tui.CompactRows("123456789\n  code", "•", 10), "\n")
	if got != "• 12345678\n  9\n    code" {
		t.Fatalf("unexpected message layout: %q", got)
	}
}
