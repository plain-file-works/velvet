package tui

import (
	"strings"
	"sync"
	"velvet/internal/tui/i18n"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/lucasb-eyer/go-colorful"
	"github.com/muesli/termenv"
)

// Header and status text inherit the terminal's foreground and background.
func ControlRow(text string, width int) string { return ansi.Truncate(text, width, "…") }

// singleLine sanitizes display metadata and keeps it on one terminal row.
func singleLine(text string) string {
	return strings.NewReplacer("\n", " ", "\t", " ").Replace(Clean(text))
}

// WithDetail keeps the main value prominent and dims its optional explanation.
func WithDetail(label, detail string) string {
	label = singleLine(label)
	if detail == "" {
		return label
	}
	return label + " \x1b[2m(" + singleLine(detail) + ")\x1b[22m"
}

// hint pairs a prominent key binding with its quieter action label.
func Hint(binding, label string) string {
	return lipgloss.NewStyle().Bold(true).Render(binding) + " " + lipgloss.NewStyle().Faint(true).Render(label)
}

// choiceRow keeps the marker at the edge and aligns selected and unselected labels.
var selectedChoiceStyle = lipgloss.NewStyle().Bold(true).Background(lipgloss.Color("12")).Foreground(lipgloss.Color("0"))

// choiceRow renders a selectable row with a marker gutter that keeps selected and unselected text aligned.
func choiceRow(label string, selected bool, w int) string {
	if selected {
		return selectedChoiceStyle.Width(w).Render(ControlRow("› "+label, w))
	}
	return ComposerRow(ControlRow("  "+label, w), w)
}

// composerShortcuts shows the chat's keyboard controls within the available width.
func composerShortcuts(width int, lang i18n.Language, busy bool) string {
	// Keep the two ways to redirect or stop work visible on narrow screens.
	if busy {
		return ControlRow(strings.Join([]string{
			Hint("Enter", lang.T("steer")), Hint("Esc", lang.T("close")),
			Hint("Ctrl+T", lang.T("transcript")), Hint("PgUp/PgDn", lang.T("history")),
		}, "   "), width)
	}
	return ControlRow(strings.Join([]string{
		Hint("Ctrl+T", lang.T("transcript")), Hint("Ctrl+V", lang.T("image")), Hint("F2", lang.T("settings_hint")),
		Hint("Enter", lang.T("send")), Hint("PgUp/PgDn", lang.T("history")), Hint("Ctrl+R", lang.T("retry")),
		Hint("Esc", lang.T("close")),
	}, "   "), width)
}

// panelStyles queries the terminal once, when the first panel is rendered.
// Return the composer style first and the more prominent user message style second.
var panelStyles = sync.OnceValues(func() (lipgloss.Style, lipgloss.Style) {
	bg := termenv.ConvertToRGB(lipgloss.DefaultRenderer().Output().BackgroundColor())

	// Use the same HSL midpoint as Lip Gloss. Tint dark backgrounds toward
	// white and light backgrounds toward black, retaining the terminal's hue.
	_, _, lightness := bg.Hsl()
	target := colorful.Color{}
	if lightness < 0.5 {
		target = colorful.Color{R: 1, G: 1, B: 1}
	}

	// Blend 12% into controls and 16% into messages to distinguish the two bands.
	return lipgloss.NewStyle().Background(lipgloss.Color(bg.BlendRgb(target, 0.12).Hex())),
		lipgloss.NewStyle().Background(lipgloss.Color(bg.BlendRgb(target, 0.16).Hex()))
})

const cursorOn, cursorOff = "\x1b[7m", "\x1b[27m"

// InputRows highlights the grapheme at the insertion point and returns its
// wrapped row. An empty line or a line ending needs one highlighted blank cell.
func InputRows(prefix string, text []rune, pos int, placeholder string, width int) (rows []string, cursorRow int) {
	value := string(text)
	offset := len(string(text[:pos]))
	hint := len(text) == 0 && placeholder != ""
	if hint {
		value = placeholder
	}
	start, end := offset, offset
	// The input position counts runes. Highlight the entire displayed
	// grapheme even if that position falls on a combining mark within it.
	for rest, state := value, -1; rest != ""; {
		cell, tail, _, next := ansi.FirstGraphemeCluster(rest, state)
		i := len(value) - len(rest)
		if offset < i+len(cell) {
			if cell != "\n" {
				start, end = i, i+len(cell)
			}
			break
		}
		rest, state = tail, next
	}
	cell := value[start:end]
	if cell == "" {
		cell = " "
	}
	wrapped := ansi.Hardwrap(prefix+value[:start]+cursorOn+cell+cursorOff+value[end:], width, true)
	// Hardwrap can move the glyph down while leaving its opening escape on
	// the previous line. Move the escape too so it cannot style row padding.
	rows = strings.Split(strings.Replace(wrapped, cursorOn+"\n", "\n"+cursorOn, 1), "\n")
	for i, row := range rows {
		if !strings.Contains(row, cursorOn) {
			continue
		}
		cursorRow = i
		if hint {
			// Keep the placeholder dim, including its wrapped continuation.
			rows[i] = strings.Replace(row, cursorOff, cursorOff+"\x1b[2m", 1) + "\x1b[22m"
			for j := i + 1; j < len(rows); j++ {
				rows[j] = "\x1b[2m" + rows[j] + "\x1b[22m"
			}
		}
		break
	}
	return rows, cursorRow
}

// ComposerRow fills the composer background to the requested number of terminal cells.
func ComposerRow(text string, width int) string {
	composerStyle, _ := panelStyles()
	return composerStyle.Render(text + strings.Repeat(" ", max(0, width-ansi.StringWidth(text))))
}

// userRow fills the user-message band to the requested number of terminal cells.
func userRow(text string, width int) string {
	_, userStyle := panelStyles()
	return userStyle.Render(text + strings.Repeat(" ", max(0, width-ansi.StringWidth(text))))
}
