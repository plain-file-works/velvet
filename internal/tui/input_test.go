package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TestInputRows verifies that the cursor styles existing text without
// shifting it, including when a wide grapheme wraps to the next row.
func TestInputRows(t *testing.T) {
	for _, tc := range []struct {
		name, text, placeholder, cell, plain string
		pos, width, row                      int
	}{
		{name: "middle", text: "123", cell: "2", plain: "› 123", pos: 1, width: 20},
		{name: "end", text: "123", cell: " ", plain: "› 123 ", pos: 3, width: 20},
		{name: "placeholder", placeholder: "Ask Velvet", cell: "A", plain: "› Ask Velvet", width: 20},
		{name: "wide wrap", text: "1界2", cell: "界", plain: "› 1\n界2", pos: 1, width: 4, row: 1},
		{name: "combining mark", text: "e\u0301x", cell: "e\u0301", plain: "› e\u0301x", pos: 1, width: 20},
		{name: "line ending", text: "1\n2", cell: " ", plain: "› 1 \n2", pos: 1, width: 20},
	} {
		rows, row := InputRows("› ", []rune(tc.text), tc.pos, tc.placeholder, tc.width)
		got := strings.Join(rows, "\n")
		if row != tc.row || !strings.Contains(rows[row], cursorOn+tc.cell+cursorOff) ||
			strings.Count(got, cursorOn) != 1 || ansi.Strip(got) != tc.plain {
			t.Errorf("%s: wrong cursor row or text: row %d, %q", tc.name, row, got)
		}
	}
}

// TestLongDraftKeepsCursorVisible checks that Home-style navigation reaches
// the start of a draft even when the last rows fill the composer.
func TestLongDraftKeepsCursorVisible(t *testing.T) {
	draft := []rune(strings.Repeat("abcdef ", 12))
	m := Chat{Draft: draft, Lang: "en", Height: 24}
	view := m.View(HistoryFrame{}, 10)
	if !strings.Contains(view, "› "+cursorOn+"a"+cursorOff) {
		t.Fatal("cursor was not visible at the start of the long draft")
	}
	m.Pos = len(draft)
	if view := m.View(HistoryFrame{}, 10); !strings.Contains(view, cursorOn+" "+cursorOff) {
		t.Fatal("cursor was not visible at the end of the long draft")
	}
}
