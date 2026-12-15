package tui

import (
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	extast "github.com/yuin/goldmark/extension/ast"
)

// markdownTable measures styled cells in terminal columns. Goldmark supplies
// a header and pads incomplete rows, including the last row of a live reply.
func markdownTable(table *extast.Table, data []byte, width int) string {
	widths := make([]int, len(table.Alignments))
	var rows [][]string
	for row := table.FirstChild(); row != nil; row = row.NextSibling() {
		style := lipgloss.NewStyle()
		if row == table.FirstChild() {
			style = style.Bold(true).Foreground(lipgloss.Color("6"))
		}
		var cells []string
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			// Escaped pipes belong to the cell, without the Markdown escape.
			value := strings.ReplaceAll(markdownInline(cell, data, style), "\\|", "|")
			i := len(cells)
			widths[i] = max(widths[i], lipgloss.Width(value))
			cells = append(cells, value)
		}
		rows = append(rows, cells)
	}

	// Codex uses one space on each side, two between columns and a
	// minimum of three content cells per column, even for short numbers.
	// https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/tui/src/markdown_render.rs#L1725-L1772
	n := len(widths)
	room := width - 2*n - 2*(n-1)
	if room < 3*n {
		return tableRecords(rows, width)
	}

	// Give short columns their natural width first. Splitting the remaining
	// space evenly caps the widest columns without iterating over long text.
	order := make([]int, n)
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return widths[order[i]] < widths[order[j]] })
	for j, i := range order {
		widths[i] = min(max(3, widths[i]), room/(n-j))
		room -= widths[i]
	}

	// Wrap each cell independently so a tall cell never shifts its neighbors.
	var out []string
	for r, row := range rows {
		parts := []string{" "}
		var rule []string
		for i, value := range row {
			if i > 0 {
				parts = append(parts, "    ")
			}
			style := lipgloss.NewStyle().Width(widths[i])
			switch table.Alignments[i] {
			case extast.AlignRight:
				style = style.Align(lipgloss.Right)
			case extast.AlignCenter:
				style = style.Align(lipgloss.Center)
			}
			parts = append(parts, style.Render(value))
			if r == 0 {
				rule = append(rule, strings.Repeat("━", widths[i]+2))
			} else if r < len(rows)-1 {
				rule = append(rule, strings.Repeat("─", widths[i]+2))
			}
		}
		for _, line := range strings.Split(lipgloss.JoinHorizontal(lipgloss.Top, parts...), "\n") {
			out = append(out, strings.TrimRight(line, " "))
		}
		if len(rule) > 0 {
			out = append(out, lipgloss.NewStyle().Faint(true).Render(strings.Join(rule, "  ")))
		}
	}
	return strings.Join(out, "\n")
}

// tableRecords keeps narrow tables readable by repeating the header as field
// labels. A streaming header can arrive before the first data row.
func tableRecords(rows [][]string, width int) string {
	full := lipgloss.NewStyle().Width(width)
	if len(rows) == 1 {
		return full.Render(strings.Join(rows[0], " | "))
	}
	labelWidth := 0
	for _, label := range rows[0] {
		labelWidth = max(labelWidth, lipgloss.Width(label))
	}
	// Match Codex's compact record layout: one leading space, a two-space
	// gap and at least twelve cells for values. Otherwise stack each field.
	var out []string
	for r, row := range rows[1:] {
		if r > 0 {
			out = append(out, lipgloss.NewStyle().Faint(true).Render(strings.Repeat("─", width)))
		}
		for i, value := range row {
			label := rows[0][i]
			if width-labelWidth-3 >= 12 {
				out = append(out, lipgloss.JoinHorizontal(lipgloss.Top, " ", full.Width(labelWidth).Render(label), "  ", full.Width(width-labelWidth-3).Render(value)))
			} else {
				out = append(out, full.PaddingLeft(min(1, width-1)).Render(label), full.PaddingLeft(min(2, width-1)).Render(value))
			}
		}
	}
	return strings.Join(out, "\n")
}
