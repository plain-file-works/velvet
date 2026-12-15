package tui

import (
	"fmt"
	"image"
	"path/filepath"
	"strings"
	"unicode"
	"velvet/internal/tui/i18n"

	"velvet/internal/acf"

	"github.com/charmbracelet/x/ansi"
)

// clean strips terminal escapes and control characters while preserving newlines and tabs for
// display.
func Clean(s string) string {
	// Keep display line breaks and tabs while dropping other control characters.
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, ansi.Strip(s))
}

// compactRows reserves the same two cells on every line, including wrapped code.
func CompactRows(text, marker string, width int) []string {
	rows := strings.Split(ansi.Hardwrap(text, width-2, true), "\n")
	for i := range rows {
		prefix := "  "
		if i == 0 {
			prefix = marker + " "
		}
		rows[i] = prefix + rows[i]
	}
	return rows
}

// assistantText uses the same layout for streaming and completed replies.
func assistantText(text string, width int, transcript bool) string {
	if transcript {
		return "Velvet\n" + text
	}
	return strings.Join(CompactRows(markdownReply(text, width-2), "•", width), "\n")
}

// CompactTokenCount formats a token count for a compact terminal label.
func CompactTokenCount(tokens int) string {
	// Use decimal units for a compact label and trim an unnecessary trailing zero.
	if tokens >= 1_000_000 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(tokens)/1_000_000), ".0") + "M"
	}
	if tokens >= 1_000 {
		return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(tokens)/1_000), ".0") + "k"
	}
	return fmt.Sprint(tokens)
}

// historyText formats one completed or streaming history entry using the
// same separators in both compact and transcript layouts.
func historyText(l Line, w int, lang i18n.Language, transcript bool) string {
	var b strings.Builder
	text := l.Text
	if !transcript && l.compact != nil {
		text = *l.compact
	}
	if transcript || l.Role != "tool" {
		for _, img := range l.images {
			if text != "" {
				text += "\n"
			}
			text += imageLabel(img, lang)
		}
	}
	if text == "" {
		return ""
	}
	text = Clean(text)
	switch l.Role {
	case "reasoning", "compaction":
		label := lang.T("thinking")
		if l.Role == "compaction" {
			label = lang.T("context_compaction")
			if l.Pruned {
				label = lang.T("context_compaction_pruned")
			}
		}
		if strings.TrimSpace(text) == "" {
			return ""
		}
		marker := "▸ "
		if l.Streaming || l.Expanded || transcript {
			marker = "▾ "
			text = marker + label + "\n  " + strings.ReplaceAll(ansi.Hardwrap(text, w-2, true), "\n", "\n  ")
		} else if l.Role == "compaction" {
			text = ansi.Truncate(marker+label, w, "…")
		} else {
			prefix := ansi.Truncate(marker+label+" ", w-2, "…")
			tail := strings.Join(strings.Fields(text), " ")
			// Keep the end of the reasoning visible. The extra cell is the
			// ellipsis inserted by TruncateLeft.
			if excess := ansi.StringWidth(prefix+tail) - w; excess > 0 {
				tail = ansi.TruncateLeft(tail, excess+1, "…")
			}
			text = prefix + tail
		}
		for _, line := range strings.Split(text, "\n") {
			b.WriteString("\x1b[2;3m" + line + "\x1b[0m\n")
		}
		b.WriteByte('\n')
	case "user":
		if !transcript {
			b.WriteString(userRow("", w) + "\n")
			for _, row := range CompactRows(text, "›", w) {
				b.WriteString(userRow(row, w) + "\n")
			}
			b.WriteString(userRow("", w) + "\n\n")
			break
		}
		for _, row := range strings.Split(ansi.Hardwrap("› "+text, w, true), "\n") {
			b.WriteString(userRow(row, w) + "\n")
		}
		b.WriteByte('\n')
	case "tool":
		if transcript {
			b.WriteString(lang.T("tool_output") + "\n")
		}
		b.WriteString(text + "\n\n")
	case "assistant":
		b.WriteString(assistantText(text, w, transcript) + "\n\n")
	case "interrupted":
		fmt.Fprintf(&b, "%s\n%s\n\n", lang.T("interrupted"), text)
	default:
		fmt.Fprintf(&b, "%s\n%s\n\n", strings.ToUpper(l.Role), text)
	}
	return b.String()
}

// Chat contains the visible state of the conversation screen.
type Chat struct {
	Lang                                  i18n.Language
	Draft                                 []rune
	Pos, Height                           int
	Scroll                                Scroll
	ContextUsed, ContextLimit             int
	ContextEstimated                      bool
	SummaryRows                           map[int]int // Maps visible disclosure rows to history entry indices.
	Images                                []acf.Attachment
	Path, WorkingDir, Model, Mode, Status string
	Transcript, Busy                      bool
}

// bottomControl uses the existing row above the draft. Its hit area covers
// only the visible label and disappears when the last row fits on screen.
func (m *Chat) bottomControl(width, y int, hidden bool) string {
	m.Scroll.Button = image.Rectangle{}
	if !hidden {
		return ComposerRow("", width)
	}
	label := "↓ " + m.Lang.T("back_to_bottom")
	full := label + " · Ctrl+End"
	if m.Scroll.NewActivity {
		full = m.Lang.T("new_activity") + " · " + full
	}
	if ansi.StringWidth(full) <= width {
		label = full
	}
	if ansi.StringWidth(label) > width {
		label = "↓"
	}
	// Center in terminal cells so translated labels and the mouse agree.
	size := ansi.StringWidth(label)
	x := (width - size) / 2
	m.Scroll.Button = image.Rect(x, y, x+size, y+1)
	return ComposerRow(strings.Repeat(" ", x)+label, width)
}

// View renders the composer and the current history page without changing its height.
func (m *Chat) View(history HistoryFrame, w int) string {
	prefix := "› "
	for _, a := range m.Images {
		prefix = imageLabel(a.Info, m.Lang) + "\n" + prefix
	}
	dl, cursorRow := InputRows(prefix, m.Draft, m.Pos, m.Lang.T("composer"), w)
	// Show the last four rows while typing at the end and follow the cursor
	// back into earlier rows when editing a long draft.
	first := min(cursorRow, max(0, len(dl)-4))
	dl = dl[first:min(len(dl), first+4)]
	// Reserve six rows for the fixed UI and spacing, plus the composer input.
	h := max(1, m.Height-6-len(dl))
	rows, hidden := history.visible(&m.Scroll, h)
	// The header and status occupy one row each above the composer.
	control := m.bottomControl(w, h+2, hidden)
	var body strings.Builder
	clear(m.SummaryRows)
	for i, row := range rows {
		if row.disclosure > 0 && m.SummaryRows != nil {
			// The header above the history occupies screen row zero.
			m.SummaryRows[i+1] = row.disclosure - 1
		}
		body.WriteString(row.text)
		body.WriteByte('\n')
	}
	for i := range dl {
		dl[i] = ComposerRow(dl[i], w)
	}
	title := strings.TrimSuffix(filepath.Base(m.Path), ".acf.zip")
	// Leave half the row for the context indicator and other session details.
	title = ansi.Truncate(singleLine(title), max(1, w/2), "…")
	header := []string{title, singleLine(m.WorkingDir), singleLine(m.Model), singleLine(m.Mode)}
	if m.Transcript {
		header = append(header, m.Lang.T("transcript_title"))
	}
	// Metadata may contain line breaks; the fixed header occupies one terminal row.
	headerText := "  " + strings.Join(header, " · ")
	counts, compact := "—", "—"
	if m.ContextLimit > 0 {
		counts = "— / " + CompactTokenCount(m.ContextLimit)
	}
	if m.ContextLimit > 0 && m.ContextUsed > 0 {
		// Use the model limit as the denominator and round to a whole percent.
		// The tildes distinguish a local estimate from provider-reported usage.
		percent := fmt.Sprintf("%.0f%%", 100*float64(m.ContextUsed)/float64(m.ContextLimit))
		used := CompactTokenCount(m.ContextUsed)
		if m.ContextEstimated {
			used = "~" + used
			percent = "~" + percent
		}
		counts = fmt.Sprintf("%s / %s (%s)", used, CompactTokenCount(m.ContextLimit), percent)
		compact = percent
	}
	usage := m.Lang.T("context_usage", counts)
	// On narrow screens drop the label first, then fall back to the percentage.
	if ansi.StringWidth(usage) > w {
		usage = counts
	}
	if ansi.StringWidth(usage) > w {
		usage = ControlRow(compact, w)
	}
	// Reserve the right-hand label and its gap before truncating session details.
	leftWidth := max(0, w-ansi.StringWidth(usage)-2)
	headerText = ControlRow(headerText, leftWidth)
	headerText += strings.Repeat(" ", w-ansi.StringWidth(headerText)-ansi.StringWidth(usage)) + usage
	return ComposerRow(ControlRow(headerText, w), w) + "\n" + body.String() + strings.Repeat("\n", h-len(rows)) + ControlRow(Clean(m.Status), w) + "\n" + control + "\n" + strings.Join(dl, "\n") + "\n" + ComposerRow("", w) + "\n" + composerShortcuts(w, m.Lang, m.Busy)
}
