package app

import (
	"strings"
	"testing"

	"velvet/internal/api"
	"velvet/internal/tui/i18n"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// readingPage extracts the five history rows of a twelve-row chat with a
// single-line draft, leaving changes in status and shortcut labels aside.
func readingPage(t *testing.T, m *ui) string {
	t.Helper()
	rows := strings.Split(ansi.Strip(m.View()), "\n")
	// The chat keeps the last terminal row free.
	if len(rows) != m.height-1 {
		t.Fatalf("unexpected chat height: %d", len(rows))
	}
	return strings.Join(rows[1:6], "\n")
}

// TestChatReadingControls adapts Codex's control_tracks_pause_activity_hover_resize_and_click.
// Velvet reserves Esc for cancellation and uses Ctrl+End to resume following.
func TestChatReadingControls(t *testing.T) {
	for _, lang := range []i18n.Language{"en", "ru", "th"} {
		m := &ui{s: &session{}, Lang: lang, width: 100, height: 12, draft: []rune("draft"), pos: 2}
		m.Update(chunk{text: "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"})
		last := readingPage(t, m)
		if !m.scroll.Button.Empty() {
			t.Fatal("return control appeared while following")
		}
		m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
		before := readingPage(t, m)
		if before == last || !strings.Contains(m.View(), lang.T("back_to_bottom")) {
			t.Fatal("wheel did not pause the chat", m.View())
		}
		m.Update(chunk{text: "\nnine\nten"})
		if readingPage(t, m) != before || !strings.Contains(m.View(), lang.T("new_activity")) {
			t.Fatal("new output displaced the reader or went unmarked", m.View())
		}
		// The transcript can follow and scroll independently of the compact chat.
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
		if !strings.Contains(readingPage(t, m), "ten") || !m.scroll.Button.Empty() {
			t.Fatal("transcript inherited the compact reading position")
		}
		m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
		readingPage(t, m)
		if m.scroll.Button.Empty() {
			t.Fatal("Page Up did not pause the transcript")
		}
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlEnd})
		if !strings.Contains(readingPage(t, m), "ten") || m.pos != 2 || string(m.draft) != "draft" {
			t.Fatal("Ctrl+End moved the caret or failed to follow")
		}
		m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
		if readingPage(t, m) != before {
			t.Fatal("the compact view lost its place")
		}
		// Only a click on the actual centered label should jump to the tail.
		target := m.scroll.Button
		click := tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonLeft, X: target.Min.X - 1, Y: target.Min.Y}
		m.Update(click)
		if readingPage(t, m) != before {
			t.Fatal("the blank margin intercepted a click")
		}
		click.X++
		m.Update(click)
		if !strings.Contains(readingPage(t, m), "ten") || !m.scroll.Button.Empty() {
			t.Fatal("click did not restore the latest page")
		}
	}
}

// TestReadingDuringReasoning keeps a visible thought open while the model
// moves on to the answer. Esc should still stop generation immediately.
func TestReadingDuringReasoning(t *testing.T) {
	m := &ui{s: &session{}, width: 70, height: 12}
	ctx, _ := m.beginWork()
	defer m.cancel()
	m.Update(chunk{summary: "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"})
	m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: tea.MouseButtonWheelUp})
	before := readingPage(t, m)
	m.Update(chunk{summary: "\nnine"})
	if readingPage(t, m) != before {
		t.Fatal("appending reasoning moved the reader")
	}
	m.Update(chunk{summaryDone: true})
	m.Update(chunk{text: "answer"})
	if after := readingPage(t, m); before != after {
		t.Fatalf("thought collapsed while being read: %q -> %q", before, after)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if ctx.Err() == nil || !m.stopped {
		t.Fatal("Escape was taken over by the scroll control")
	}
}

// TestOffscreenThoughtFolds protects the default compact display when
// the reader is paused far above the active reasoning.
func TestOffscreenThoughtFolds(t *testing.T) {
	m := &ui{s: &session{}, width: 70, height: 12}
	m.Update(chunk{summary: "earlier thought"})
	m.Update(chunk{summaryDone: true})
	if m.s.lines[0].Expanded {
		t.Fatal("a thought stayed open while following")
	}
	m.Update(chunk{summary: "one\ntwo\nthree\nfour\nfive\nsix\nseven"})
	m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	readingPage(t, m)
	m.Update(chunk{summaryDone: true})
	m.Update(chunk{summary: "offscreen"})
	m.Update(chunk{summaryDone: true})
	if !m.s.lines[1].Expanded || m.s.lines[2].Expanded {
		t.Fatal("only the visible thought should stay open")
	}
}

// TestToolContinuationKeepsReading runs the actual tool and HTTP continuation
// while a user is reading an earlier page, then scrolls to the new reply.
func TestToolContinuationKeepsReading(t *testing.T) {
	m := steerChat(t, toolServer(t, nil, "read_files"))
	m.height = 12
	if err := m.s.userMessage("one\ntwo\nthree\nfour\nfive\nsix\nseven\neight", nil); err != nil {
		t.Fatal(err)
	}
	m.beginWork()
	m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	before := readingPage(t, m)
	call := api.ToolCall{ID: "read", Name: "read_files", Arguments: `{"files":[{"path":"missing"}]}`}
	_, cmd := m.Update(chunk{done: true, a: api.Reply{Calls: []api.ToolCall{call}}})
	driveChat(t, m, cmd)
	if after := readingPage(t, m); before != after || m.scroll.Button.Empty() {
		t.Fatalf("tool continuation moved the reader: %q -> %q", before, after)
	}
	for range 4 {
		m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
		readingPage(t, m)
	}
	if !strings.Contains(readingPage(t, m), "done") || !m.scroll.Button.Empty() {
		t.Fatal("Page Down did not rejoin the latest answer", m.View())
	}
}
