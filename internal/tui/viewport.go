package tui

import (
	"image"
	"strings"
	"unicode"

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

// Frame invalidates changed content without formatting it. Even the live
// tail can stay offscreen for the entire time a reader is scrolled up.
func (c *HistoryCache) Frame(lines []Line, partial string, transcript bool, width int, lang i18n.Language) HistoryFrame {
	if c.width != width || c.lang != lang || c.transcript != transcript || len(c.entries) > len(lines) {
		*c = HistoryCache{width: width, lang: lang, transcript: transcript}
	}
	c.entries = append(c.entries, make([][]string, len(lines)-len(c.entries))...)
	if c.partial != partial {
		c.partial = partial
		c.partialRows = nil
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
	// The live reply replaces the implicit blank line at the end.
	if i == len(f.lines) {
		if f.cache.partial == "" {
			return []string{""}
		}
		if f.cache.partialRows == nil {
			c := f.cache
			text := assistantText(Clean(c.partial), c.width, c.transcript)
			c.partialRows = strings.Split(ansi.Hardwrap(text, c.width, true), "\n")
		}
		return f.cache.partialRows
	}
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

// position identifies a wrapped row within one display entry. The live
// answer occupies len(lines), the same index it gets when committed.
type position struct {
	entry, row int
}

// Scroll keeps one view's reading position across frames. Its zero value
// follows the latest output. Positive Delta moves up, negative moves down.
type Scroll struct {
	Delta       int
	Button      image.Rectangle
	NewActivity bool
	top         position
	last        int
	reading     bool
	width       int
	before      []string
}

// Prepend keeps the same entry at the top when older history arrives.
func (s *Scroll) Prepend(count int) {
	if s.reading {
		s.top.entry += count
		s.last += count
	}
}

// Reading reports whether the paused page contains this entry, so finishing
// a live thought need not collapse the passage currently on screen.
func (s Scroll) Reading(entry int) bool {
	return s.reading && s.top.entry <= entry && entry <= s.last
}

// textLength counts visible non-space characters. Terminal styles,
// indentation and padding can all change when the width changes.
func textLength(row string) int {
	n := 0
	for _, r := range ansi.Strip(row) {
		if !unicode.IsSpace(r) {
			n++
		}
	}
	return n
}

// anchor remembers the wrapped prefix by reference. Only a resize needs
// to measure its text, even when reading deep inside a large tool output.
func (s *Scroll) anchor(f HistoryFrame, p position) {
	s.reading = true
	s.top = p
	s.width = f.cache.width
	s.before = f.entryRows(p.entry)[:p.row]
}

// reflow maps the same passage into a new layout. Keep the original prefix
// across repeated resizes so rounding to a row never compounds.
func (s *Scroll) reflow(f HistoryFrame) {
	s.width = f.cache.width
	offset := 0
	for _, row := range s.before {
		offset += textLength(row)
	}
	block := f.entryRows(s.top.entry)
	s.top.row = 0
	for i, row := range block {
		s.top.row = i
		offset -= textLength(row)
		if offset < 0 {
			break
		}
	}
}

// historyRow carries visible text, its source position and an optional
// one-based disclosure index.
type historyRow struct {
	text string
	position
	disclosure int
}

// window locates a page relative to the end, wrapping only as far back as
// needed. Dialogs omit trailing blank rows from their available history.
func (f HistoryFrame) window(offset, height int, trim bool) ([]historyRow, int) {
	if height == 0 || f.cache == nil {
		return nil, 0
	}
	total := 0
	for i := len(f.lines); i >= 0; i-- {
		block := f.entryRows(i)
		if trim && total == 0 {
			for len(block) > 0 && block[len(block)-1] == "" {
				block = block[:len(block)-1]
			}
		}
		total += len(block)
		// Rows beyond the requested distance belong above the first
		// visible row in this entry.
		if total >= height+offset {
			return f.page(position{i, total - height - offset}, height), offset
		}
	}
	// Overscrolling starts at the first row and keeps the page full.
	return f.page(position{}, min(height, total)), max(0, total-height)
}

// page walks from a reading position, crossing entry boundaries only for
// the requested scroll and the visible rows. Hidden entries contribute zero.
func (f HistoryFrame) page(p position, height int) []historyRow {
	for p.row < 0 && p.entry > 0 {
		p.entry--
		p.row += len(f.entryRows(p.entry))
	}
	p.row = max(0, p.row)
	rows := make([]historyRow, 0, height)
	for ; p.entry <= len(f.lines) && len(rows) < height; p.entry++ {
		block := f.entryRows(p.entry)
		for ; p.row < len(block) && len(rows) < height; p.row++ {
			row := historyRow{text: block[p.row], position: p}
			if p.row == 0 && p.entry < len(f.lines) && !f.cache.transcript {
				l := f.lines[p.entry]
				if !l.Streaming && (l.Role == "reasoning" || l.Role == "compaction") {
					row.disclosure = p.entry + 1
				}
			}
			rows = append(rows, row)
		}
		// Carry any remaining downward scroll into the next entry.
		p.row -= len(block)
	}
	return rows
}

// visible follows the tail until a scroll actually moves the page. While
// reading, only an explicit downward scroll to the end resumes following.
func (f HistoryFrame) visible(s *Scroll, height int) ([]historyRow, bool) {
	delta := s.Delta
	s.Delta = 0
	// A replaced journal can remove the entry the user was reading.
	if !s.reading || s.top.entry > len(f.lines) {
		*s = Scroll{}
		rows, moved := f.window(max(0, delta), height, false)
		if moved > 0 {
			s.anchor(f, rows[0].position)
			s.last = rows[len(rows)-1].entry
		}
		return rows, s.reading
	}
	if s.width != f.cache.width && len(s.before) > 0 {
		s.reflow(f)
	}
	p := s.top
	// If the entry shrank, stay inside it before applying the user's scroll.
	p.row = min(p.row, max(0, len(f.entryRows(p.entry))-1)) - delta
	// One extra row distinguishes an exact fit from unseen output without
	// measuring the rest of a long transcript.
	rows := f.page(p, height+1)
	hidden := len(rows) > height
	if !hidden && delta < 0 {
		*s = Scroll{}
		rows, _ = f.window(0, height, false)
		return rows, false
	}
	// A taller window can reveal the tail. Leave any spare space below
	// the last row so displaying more output never moves the first row.
	if hidden {
		rows = rows[:height]
	} else {
		s.NewActivity = false
	}
	if delta != 0 {
		s.anchor(f, rows[0].position)
	}
	s.last = rows[len(rows)-1].entry
	return rows, hidden
}
