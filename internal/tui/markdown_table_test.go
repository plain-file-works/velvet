package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// These layout cases adapt the terminal examples in Codex CLI's Markdown tests.
// https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/tui/src/markdown_render_tests.rs#L1868-L2116

// TestTableLayout checks column spacing, Markdown alignment and separators
// between logical rows, including one whose description spans two lines.
func TestTableLayout(t *testing.T) {
	for _, tc := range []struct {
		source string
		width  int
		want   string
	}{
		{"| A | B |\n|---|---|\n| 1 | 2 |", 60, " A      B\n━━━━━  ━━━━━\n 1      2"},
		{"Left | Center | Right\n:---|:---:|---:\na | b | c", 60, " Left    Center    Right\n━━━━━━  ━━━━━━━━  ━━━━━━━\n a         b           c"},
		{"Key | Notes\n---|---\n-v | very verbose\n-q | quiet", 16, " Key    Notes\n━━━━━  ━━━━━━━━━\n -v     very\n        verbose\n─────  ─────────\n -q     quiet"},
		{"> | A | B |\n> |---|---|\n> | 1 | 2 |", 60, "│  A      B\n│ ━━━━━  ━━━━━\n│  1      2"},
		{"| Col |\n|---|\n| a \\| b |", 60, " Col\n━━━━━━━\n a | b"},
		{"| A | B |\n|---|---|\n| | **界** |", 12, " A      B\n━━━━━  ━━━━━\n        界"},
	} {
		if got := ansi.Strip(markdownReply(tc.source, tc.width)); got != tc.want {
			t.Errorf("width %d: got %q, want %q", tc.width, got, tc.want)
		}
	}
}

// TestNarrowTable checks aligned and stacked records and a header arriving
// before any rows. Rich values must survive both layouts without clipping.
func TestNarrowTable(t *testing.T) {
	const header = "| Key | Info | More | Last |\n|---|---|---|---|\n"
	const source = header + "| one | **bold** | `code` | [file](foo) |\n| two | x | y | z |"
	for _, width := range []int{16, 20} {
		got := ansi.Strip(markdownReply(source, width))
		for _, want := range []string{"Key", "Info", "More", "Last", "one", "bold", "code", "file (foo)", "two", strings.Repeat("─", width)} {
			if !strings.Contains(got, want) {
				t.Errorf("missing %q in %q", want, got)
			}
		}
		if strings.Contains(got, "━") || strings.Contains(got, " Key   one") != (width == 20) {
			t.Errorf("unexpected record layout: %q", got)
		}
	}
	if got := ansi.Strip(markdownReply(header, 16)); !strings.Contains(got, "Last") {
		t.Fatal(got)
	}
}

// TestTableWidth checks that wrapping a long path or a wide glyph stays
// inside the message margin on either side of the grid width threshold.
func TestTableWidth(t *testing.T) {
	const source = "File | Notes | Count\n---|---|---:\n`internal/tui/markdown_table.go` | **Пример 界面** | 123\nshort | 🙂 | 4"
	for width := 8; width <= 80; width++ {
		for _, line := range strings.Split(markdownReply(source, width), "\n") {
			if ansi.StringWidth(line) > width {
				t.Fatalf("width %d exceeded by %q", width, line)
			}
		}
	}
}

// TestTableStream checks that a wider second row can reflow an earlier
// row while transcript and code blocks preserve the literal Markdown.
func TestTableStream(t *testing.T) {
	const start = "A | B\n---|---\n1 | 2"
	const reply = start + "\nlonger | 3"
	var c HistoryCache
	first := scrollPage(c.Frame(nil, start, false, 40, "en"), &Scroll{}, 10)
	last := scrollPage(c.Frame(nil, reply, false, 40, "en"), &Scroll{}, 10)
	if !strings.Contains(first, "━━━━━  ━━━━━") || !strings.Contains(last, "━━━━━━━━  ━━━━━") {
		t.Fatal(first, last)
	}
	if got := scrollPage(c.Frame([]Line{{Role: "assistant", Text: reply}}, "", false, 40, "en"), &Scroll{}, 10); strings.TrimRight(got, "\n") != last {
		t.Fatalf("saved table differs: %q vs %q", got, last)
	}
	if !strings.Contains(assistantText(reply, 40, true), reply) || strings.Contains(markdownReply("~~~\n"+reply+"\n~~~", 40), "━") {
		t.Fatal("literal Markdown was formatted")
	}
}
