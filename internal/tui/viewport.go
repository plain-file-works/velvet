package tui

import (
	"slices"
	"strings"

	"velvet/internal/tui/i18n"

	"github.com/charmbracelet/x/ansi"
)

// HistoryCache stores wrapping and styles for completed entries in one layout.
// Untouched entries have nil rows. New entries extend the cache, and callers
// clear it when replacing the underlying history.
type HistoryCache struct {
	width                 int
	lang                  i18n.Language
	transcript            bool
	entries               [][]string
	partial, thinking     string
	partialRows, liveRows []string
}

// HistoryFrame lends the visible panels the history for one render. It can
// format entries on demand while the caller keeps the underlying lines stable.
type HistoryFrame struct {
	cache *HistoryCache
	lines []Line
}

// Frame selects a layout and updates the transient tail. Completed entries
// are formatted later, only when a viewport needs their wrapped row count.
func (c *HistoryCache) Frame(lines []Line, partial string, transcript bool, width int, lang i18n.Language) HistoryFrame {
	if c.width != width || c.lang != lang || c.transcript != transcript || len(c.entries) > len(lines) {
		*c = HistoryCache{width: width, lang: lang, transcript: transcript}
	}
	c.entries = append(c.entries, make([][]string, len(lines)-len(c.entries))...)
	if c.partial != partial {
		c.partial = partial
		c.partialRows = nil
		if partial != "" {
			c.partialRows = strings.Split(ansi.Hardwrap(assistantText(Clean(partial), width, transcript), width, true), "\n")
		}
	}
	return HistoryFrame{cache: c, lines: lines}
}

// Invalidate discards the layout of a single entry after an in-place change.
func (c *HistoryCache) Invalidate(index int) {
	if index < len(c.entries) {
		c.entries[index] = nil
	}
}

// entryRows wraps an entry once. Streaming reasoning can replace rows until
// the same entry becomes a completed, independently foldable block.
func (f HistoryFrame) entryRows(i int) []string {
	l, c := f.lines[i], f.cache
	if l.Streaming {
		if c.liveRows == nil || c.thinking != l.Text {
			c.thinking = l.Text
			c.liveRows = renderedRows(l, c.width, c.lang, c.transcript)
		}
		return c.liveRows
	}
	if c.entries[i] == nil {
		c.entries[i] = renderedRows(l, c.width, c.lang, c.transcript)
	}
	return c.entries[i]
}

// renderedRows retains the entry's blank separators and leaves the final
// implicit empty row for the frame to provide after the newest entry.
func renderedRows(l Line, width int, lang i18n.Language, transcript bool) []string {
	text := historyText(l, width, lang, transcript)
	if text == "" {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(ansi.Hardwrap(text, width, true), "\n"), "\n")
}

// historyRow carries visible text and an optional one-based disclosure index.
type historyRow struct {
	text       string
	disclosure int
}

// window returns the visible rows in reading order and clamps overscroll.
// Dialogs trim trailing blank rows so they can show more recent chat content.
func (f HistoryFrame) window(offset, height int, trim bool) ([]historyRow, int) {
	rows := make([]historyRow, 0, height)
	if height == 0 {
		return rows, 0
	}
	rows, total := f.scan(rows, offset, height, trim)
	if offset > 0 && len(rows) < height {
		// Reaching the start gives the total rendered height. Reuse the
		// prepared rows to fill the viewport at the clamped offset.
		offset = max(0, total-height)
		rows, _ = f.scan(rows[:0], offset, height, trim)
	}
	slices.Reverse(rows)
	return rows, offset
}

// scan walks back from the latest message and stops once the window is full.
// Rows skipped on a scroll use cached lengths, so only newly reached blocks
// require Markdown rendering and wrapping.
func (f HistoryFrame) scan(visible []historyRow, skip, height int, trim bool) ([]historyRow, int) {
	total := 0
	// take consumes one block's rows from bottom to top, collecting only the
	// part that intersects the window.
	take := func(rows []string, disclosure int) {
		if trim && total == 0 {
			for len(rows) > 0 && rows[len(rows)-1] == "" {
				rows = rows[:len(rows)-1]
			}
		}
		total += len(rows)
		end := len(rows) - skip
		skip = max(0, -end)
		start := max(0, end-(height-len(visible)))
		for j := end - 1; j >= start; j-- {
			row := historyRow{text: rows[j]}
			if j == 0 {
				row.disclosure = disclosure
			}
			visible = append(visible, row)
		}
	}
	if f.cache != nil {
		if f.cache.partial == "" {
			take([]string{""}, 0)
		} else {
			take(f.cache.partialRows, 0)
		}
	}
	for i := len(f.lines) - 1; i >= 0 && len(visible) < height; i-- {
		l := f.lines[i]
		disclosure := 0
		if !f.cache.transcript && !l.Streaming && (l.Role == "reasoning" || l.Role == "compaction") {
			disclosure = i + 1
		}
		take(f.entryRows(i), disclosure)
	}
	return visible, total
}
