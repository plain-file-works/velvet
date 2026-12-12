package tui

import (
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TestHistoryViewportMatchesFullLayout guards wrapping, padding, disclosure
// rows and overscroll when the chat uses individual cached entries.
func TestHistoryViewportMatchesFullLayout(t *testing.T) {
	lines := []Line{
		{Role: "user", Text: "Please check these changes and make sure that the code exits safely."},
		{Role: "assistant", Text: "## Checked\n\n- One **Markdown** item\n- `Another` item"},
		{Role: "reasoning", Text: "A second detail to think about."},
		{Role: "assistant", Text: "Some text\n\n```text\nwith some indentation:\n    code\n```"},
		{Role: "compaction", Text: "Summary of earlier messages.", Expanded: true},
		{Role: "interrupted", Text: "A message that did not complete."},
		{Role: "user", Text: "Follow up 👋\n\nMore"},
		{Role: "tool", Text: "An example of longer output from a tool that must wrap in both views."},
	}
	for _, width := range []int{10, 29, 80} {
		for _, transcript := range []bool{false, true} {
			for _, partial := range []string{"", "**Draft** still arriving\n\n"} {
				var cache HistoryCache
				frame := cache.Frame(lines, partial, transcript, width, "en")
				var full strings.Builder
				for _, line := range lines {
					full.WriteString(historyText(line, width, "en", transcript))
				}
				if partial != "" {
					full.WriteString(assistantText(Clean(partial), width, transcript))
				}
				for _, trim := range []bool{false, true} {
					text := full.String()
					if trim {
						text = strings.TrimRight(text, "\n")
					}
					all := strings.Split(ansi.Hardwrap(text, width, true), "\n")
					for _, height := range []int{1, 13, 60} {
						for _, scroll := range []int{0, 5, 12, 100} {
							rows, offset := frame.window(scroll, height, trim)
							expectedOffset := min(scroll, max(0, len(all)-height))
							end := len(all) - expectedOffset
							want := all[max(0, end-height):end]
							got := make([]string, len(rows))
							for i, row := range rows {
								got[i] = row.text
								text := ansi.Strip(row.text)
								if row.disclosure > 0 && (transcript || !strings.HasPrefix(text, "▸ ") && !strings.HasPrefix(text, "▾ ")) {
									t.Fatalf("unexpected disclosure row: %+v", row)
								}
							}
							if offset != expectedOffset || !slices.Equal(got, want) {
								t.Fatalf("width %d, transcript %t, trim %t, scroll %d, height %d: got %q (%d), want %q (%d)", width, transcript, trim, scroll, height, got, offset, want, expectedOffset)
							}
						}
					}
				}
			}
		}
	}
}

// TestHistoryCacheFormatsOnlyNeededEntries checks that a stream leaves the
// stable rows alone and a disclosure refresh only invalidates its own block.
func TestHistoryCacheFormatsOnlyNeededEntries(t *testing.T) {
	lines := []Line{
		{Role: "assistant", Text: "An older reply."},
		{Role: "compaction", Text: "Earlier details.\n\nMore detail."},
		{Role: "user", Text: "Recent question."},
		{Role: "reasoning", Text: "First thought.", Streaming: true},
	}
	var cache HistoryCache
	frame := cache.Frame(lines, "", false, 80, "en")
	frame.window(0, 6, false)
	if cache.entries[0] != nil || cache.entries[1] != nil || len(cache.entries[2]) == 0 || cache.entries[3] != nil {
		t.Fatal("only the recent completed entry should be cached")
	}
	stable := &cache.entries[2][0]
	lines[3].Text = "Updated streaming thought."
	rows, _ := cache.Frame(lines, "", false, 80, "en").window(0, 6, false)
	// hasUpdatedThought identifies the new text regardless of which row it occupies.
	hasUpdatedThought := func(row historyRow) bool { return strings.Contains(row.text, "Updated streaming thought.") }
	if !slices.ContainsFunc(rows, hasUpdatedThought) {
		t.Fatalf("streamed reasoning was not refreshed: %+v", rows)
	}
	lines[3].Streaming = false
	cache.Frame(lines, "Current answer.", false, 80, "en").window(0, 8, false)
	if &cache.entries[2][0] != stable || len(cache.entries[3]) == 0 || cache.entries[0] != nil {
		t.Fatal("finishing reasoning should preserve the cached history")
	}
	cache.Frame(lines, "", false, 80, "en").window(0, 40, false)
	lines[1].Expanded = true
	cache.Invalidate(1)
	rows, _ = cache.Frame(lines, "", false, 80, "en").window(0, 40, false)
	expanded := false
	for _, row := range rows {
		if strings.Contains(row.text, "More detail.") {
			expanded = true
		}
	}
	if !expanded || &cache.entries[2][0] != stable {
		t.Fatal("only the unfolded entry should have been rendered again")
	}
}
