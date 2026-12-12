package tui

import (
	"strings"
	"velvet/internal/tui/i18n"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Picker tracks the highlighted row separately from confirmation so Esc can discard a selection.
type Picker struct {
	Lang          i18n.Language
	Width, Height int
	Title         string
	Choices       []string
	Values        []string // Optional second column for settings.
	Details       map[int]string
	Footer        string // Optional controls for a specialized picker.
	Note          string
	ReserveNote   bool // Keep the hint row in place while the selection moves.
	Index         int
	Confirmed     bool
}

// Init waits for keyboard input or the initial terminal size.
func (p *Picker) Init() tea.Cmd { return nil }

// Update moves the highlighted choice and records whether the user confirmed before leaving the
// Picker.
func (p *Picker) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if size, ok := msg.(tea.WindowSizeMsg); ok {
		p.Width, p.Height = size.Width, size.Height
	}
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.String() {
		case "up", "k":
			p.Index = max(0, p.Index-1)
		case "down", "j":
			p.Index = min(len(p.Choices)-1, p.Index+1)
		case "enter":
			p.Confirmed = true
			return p, tea.Quit
		case "esc", "ctrl+c":
			return p, tea.Quit
		}
	}
	return p, nil
}

// View marks the selected option and displays the keys for confirming or cancelling.
func (p *Picker) View() string {
	w, h := max(1, p.Width), max(1, p.Height)
	// Keep the footer and selection visible when the terminal is resized.
	padded := h >= 6+min(3, len(p.Choices))
	showNote := h >= 3 && (p.ReserveNote || p.Note != "")
	fixed := 2 // Title and footer
	if padded {
		fixed += 3
	}
	if showNote {
		fixed++
	}
	// Fit the largest visible slice above the footer and scroll to the selection.
	count := min(len(p.Choices), max(1, h-fixed))
	start := max(0, p.Index-count+1)
	rows := make([]string, max(0, h-count-fixed))
	blank := ComposerRow("", w)
	if padded {
		rows = append(rows, blank)
	}
	rows = append(rows, ComposerRow(ControlRow("  "+p.Title, w), w))
	if padded {
		rows = append(rows, blank)
	}
	column := 0
	if len(p.Values) > 0 {
		for _, name := range p.Choices {
			column = max(column, ansi.StringWidth(singleLine(name)))
		}
	}
	// Keep room for the marker and spacing, and leave at least half of the
	// usable width for the values column.
	column = min(column, max(1, (w-4)/2))
	for i := start; i < start+count; i++ {
		label := singleLine(p.Choices[i])
		if i < len(p.Values) {
			name := ControlRow(label, column)
			// Reset intensity only so the selection background spans both columns.
			label = "\x1b[1m" + name + "\x1b[22m" + strings.Repeat(" ", column-ansi.StringWidth(name)+2) + WithDetail(p.Values[i], p.Details[i])
		}
		rows = append(rows, choiceRow(label, i == p.Index, w))
	}
	if padded {
		rows = append(rows, blank)
	}
	if showNote {
		rows = append(rows, lipgloss.NewStyle().Faint(true).Italic(true).Render(ControlRow("  "+p.Note, w)))
	}
	footer := p.Footer
	if footer == "" {
		footer = strings.Join([]string{
			Hint("↑/↓", p.Lang.T("select")), Hint("Enter", p.Lang.T("confirm")), Hint("Esc", p.Lang.T("cancel")),
		}, "   ")
	}
	rows = append(rows, ControlRow("  "+footer, w))
	return strings.Join(rows[max(0, len(rows)-h):], "\n")
}
