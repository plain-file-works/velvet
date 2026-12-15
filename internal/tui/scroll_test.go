package tui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Reading and resize cases follow the terminal behavior exercised in
// https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/tui/src/transcript_view_tests.rs
// and transcript_view/follow_control_tests.rs.

// scrollPage compares terminal text, including separators, independently
// of the entry indices used to produce it.
func scrollPage(f HistoryFrame, s *Scroll, height int) string {
	rows, _ := f.visible(s, height)
	text := make([]string, len(rows))
	for i, row := range rows {
		text[i] = ansi.Strip(row.text)
	}
	return strings.Join(text, "\n")
}

// TestScrollFollowsUntilMovement covers no_op_scroll_keeps_following_and_real_scroll_pauses.
// The first real row of movement pauses following, with no bottom threshold.
func TestScrollFollowsUntilMovement(t *testing.T) {
	var cache HistoryCache
	s := Scroll{Delta: 3}
	f := cache.Frame(nil, "short", false, 40, "en")
	if _, hidden := f.visible(&s, 3); s.reading || hidden {
		t.Fatal("an ineffective wheel event paused following")
	}
	f = cache.Frame(nil, "one\ntwo\nthree\nfour\nfive", false, 40, "en")
	s.Delta = 1
	if rows, hidden := f.visible(&s, 3); !hidden || !s.reading || !strings.Contains(rows[0].text, "two") {
		t.Fatal("a single row of movement did not pause the live answer")
	}
	// A taller viewport may reveal the tail without resuming follow mode.
	if _, hidden := f.visible(&s, 6); hidden || !s.reading {
		t.Fatal("resize changed the reading intent or kept a redundant button")
	}
	s.Delta = -1
	if _, hidden := f.visible(&s, 3); s.reading || hidden {
		t.Fatal("scrolling to the bottom did not resume following")
	}
}

// TestReadingAcrossHeightChanges adapts height_changes_backfill_after_empty_click_but_preserve_deliberate_pause.
// An enlarged window can show the tail without moving the reader's first row.
func TestReadingAcrossHeightChanges(t *testing.T) {
	var c HistoryCache
	var lines []string
	for i := range 60 {
		lines = append(lines, fmt.Sprintf("row %02d", i))
	}
	reply := strings.Join(lines, "\n")
	f := c.Frame(nil, reply, false, 120, "en")
	s := Scroll{Delta: 6}
	before := scrollPage(f, &s, 24)
	for _, height := range []int{50, 24, 50} {
		if got := scrollPage(f, &s, height); !strings.HasPrefix(got, before) || !s.reading {
			t.Fatalf("height %d moved the paused page to %q", height, got)
		}
	}
	f = c.Frame(nil, reply+"\nnew output", false, 120, "en")
	if got := scrollPage(f, &s, 50); !strings.HasPrefix(got, before) || !strings.Contains(got, "new output") {
		t.Fatalf("new output moved the top row or went missing: %q", got)
	}
}

// TestReadingAcrossHistoryChanges covers reading_survives_prepend_and_new_output_then_returns_to_latest.
// The anchor counts entries while the viewport itself counts wrapped rows.
func TestReadingAcrossHistoryChanges(t *testing.T) {
	lines := []Line{{Role: "assistant", Text: "older\nline two"}, {Role: "assistant", Text: "current\nlast line"}}
	var c HistoryCache
	s := Scroll{Delta: 3}
	before := scrollPage(c.Frame(lines, "", false, 40, "en"), &s, 3)
	lines = append([]Line{{Role: "user", Text: "earlier page"}}, lines...)
	s.Prepend(1)
	c = HistoryCache{}
	f := c.Frame(lines, "new output", false, 40, "en")
	if got := scrollPage(f, &s, 3); got != before || strings.Contains(got, "new output") {
		t.Fatalf("reading position moved from %q to %q", before, got)
	}
	s.Delta = -100
	if got := scrollPage(f, &s, 3); !strings.Contains(got, "new output") || s.reading {
		t.Fatal("overscroll did not return to latest", got)
	}
}

// TestReadingLiveReply covers the live reader's transition to a committed
// reply, a new live tail, resize and return to the latest output.
func TestReadingLiveReply(t *testing.T) {
	for _, transcript := range []bool{false, true} {
		var c HistoryCache
		s := Scroll{Delta: 2}
		lines := []Line{{Role: "user", Text: "before"}}
		const reply = "zero\none\ntwo\nthree\nfour\nfive"
		before := scrollPage(c.Frame(lines, reply, transcript, 40, "en"), &s, 2)
		lines = append(lines, Line{Role: "assistant", Text: reply})
		for _, tail := range []string{"", "new tail", "new tail\nmore"} {
			for _, width := range []int{40, 12, 40} {
				got := scrollPage(c.Frame(lines, tail, transcript, width, "en"), &s, 2)
				if got != before || !strings.Contains(got, "two") {
					t.Fatalf("transcript=%t: %q shifted to %q", transcript, before, got)
				}
			}
		}
	}
}

// TestReadingWrappedPassage follows repeated_resize_preserves_plain_and_markdown_passages_before_the_next_draw.
// Widening the terminal should keep the word at the top within sight.
func TestReadingWrappedPassage(t *testing.T) {
	var words []string
	for i := range 40 {
		words = append(words, fmt.Sprintf("café%02d", i))
	}
	for _, transcript := range []bool{false, true} {
		var c HistoryCache
		s := Scroll{Delta: 5}
		lines := []Line{{Role: "assistant", Text: strings.Join(words, " ")}}
		// Paint the same passage with different wrapping widths.
		paint := func(width int) string {
			return scrollPage(c.Frame(lines, "", transcript, width, "en"), &s, 3)
		}
		before := paint(18)
		word := strings.Fields(before)[1]
		if wide := paint(34); !strings.Contains(wide, word) {
			t.Fatalf("lost %q after resize: %q -> %q", word, before, wide)
		}
		if got := paint(18); got != before {
			t.Fatalf("resize round trip drifted from %q to %q", before, got)
		}
	}
}

// TestReadingSkipsHiddenOutput makes sure a paused view never renders a
// growing hidden tail just to calculate a distance from the bottom.
func TestReadingSkipsHiddenOutput(t *testing.T) {
	var c HistoryCache
	s := Scroll{Delta: 20}
	lines := []Line{{Role: "assistant", Text: "one\ntwo\nthree\nfour"}}
	before := scrollPage(c.Frame(lines, "", false, 40, "en"), &s, 2)
	lines = append(lines, make([]Line, 50_000)...)
	last := len(lines) - 1
	lines[last] = Line{Role: "assistant", Text: "latest"}
	f := c.Frame(lines, "hidden", false, 40, "en")
	if got := scrollPage(f, &s, 2); got != before || c.entries[last] != nil || c.partialRows != nil {
		t.Fatal("the reader moved or formatted offscreen output")
	}
}
