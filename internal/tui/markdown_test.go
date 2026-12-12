package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// These cases exercise terminal layout after stripping presentation-only ANSI styles.
func TestMarkdownReply(t *testing.T) {
	for _, tc := range []struct{ source, want string }{
		{"## Title\n\n**bold** and *italic* with `go`", "Title\n\nbold and italic with go"},
		{"1. one\n   - two\n2. three", "1. one\n   - two\n2. three"},
		{"~~~go\n  **literal**\n\nend", "    **literal**\n  \n  end"},
		{"~~~go\n  **literal**\n\nend\n~~~", "    **literal**\n  \n  end"},
		{"[source](README.md)", "source (README.md)"},
	} {
		if got := ansi.Strip(markdownReply(tc.source, 60)); got != tc.want {
			t.Errorf("render %q: got %q, want %q", tc.source, got, tc.want)
		}
	}
	got := ansi.Strip(markdownReply("- alpha beta gamma", 10))
	if !strings.Contains(got, "\n  beta") {
		t.Errorf("missing hanging indent: %q", got)
	}
}
