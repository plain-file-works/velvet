package tui

import (
	"strings"
	"velvet/internal/tui/i18n"

	"velvet/internal/acf"

	"github.com/charmbracelet/x/ansi"
)

// Question holds the user's selection and draft while a tool waits for a reply.
type Question struct {
	Lang                i18n.Language
	Prompt              string
	Options             []string
	Text                []rune
	Pos, Choice, Scroll int
	Images              []acf.Attachment
	Status              string
}

// View wraps the question and keeps the selected answer and footer visible.
func (q *Question) View(width, height int, history HistoryFrame) string {
	inner := max(1, width-2)
	blank := ComposerRow("", width)
	var rows []string
	if height >= 12 {
		rows = append(rows, blank)
	}
	for _, row := range strings.Split(ansi.Hardwrap(Clean(q.Prompt), inner, true), "\n") {
		rows = append(rows, ComposerRow("  "+row, width))
	}
	rows = append(rows, blank)
	selected := 0
	for i := 0; i <= len(q.Options); i++ {
		var lines []string
		cursorRow := 0
		if i == q.Choice && i == len(q.Options) {
			lines, cursorRow = InputRows(q.Lang.T("answer"), q.Text, q.Pos, "", inner)
		} else {
			label := q.Lang.T("answer") + string(q.Text)
			if i < len(q.Options) {
				label = Clean(q.Options[i])
			}
			lines = strings.Split(ansi.Hardwrap(label, inner, true), "\n")
		}
		if i == q.Choice {
			selected = len(rows) + cursorRow
		}
		for j, row := range lines {
			if i == q.Choice && j > 0 {
				rows = append(rows, selectedChoiceStyle.Width(width).Render("  "+row))
			} else {
				rows = append(rows, choiceRow(row, i == q.Choice, width))
			}
		}
	}
	if q.Choice == len(q.Options) {
		for _, a := range q.Images {
			rows = append(rows, ComposerRow(ControlRow("  "+Clean(imageLabel(a.Info, q.Lang)), width), width))
		}
	}
	var footer []string
	if height >= 12 {
		footer = append(footer, blank)
	}
	if q.Status != "" {
		footer = append(footer, ControlRow("  "+Clean(q.Status), width))
	}
	footer = append(footer, ControlRow("  "+strings.Join([]string{
		Hint("↑/↓", q.Lang.T("select")), Hint("Enter", q.Lang.T("submit")), Hint("Esc", q.Lang.T("skip")),
		Hint("Ctrl+V", q.Lang.T("image")), Hint("PgUp/PgDn", q.Lang.T("scroll")),
	}, "   "), width))
	// Keep the controls visible and anchor the question viewport to the choice.
	h := min(len(rows), max(1, height-len(footer)))
	base := max(0, selected-h+1)
	start := min(max(0, base+q.Scroll), len(rows)-h)
	q.Scroll = start - base
	// Fill the remaining height above the question with the latest chat rows.
	available := max(0, height-h-len(footer))
	contextRows, _ := history.window(0, available, true)
	out := make([]string, available-len(contextRows))
	for _, row := range contextRows {
		out = append(out, row.text)
	}
	out = append(out, rows[start:start+h]...)
	return strings.Join(append(out, footer...), "\n")
}
