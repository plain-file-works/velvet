package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"strings"
	"testing"
	"velvet/internal/acf"
)

// TestRepairPicker checks that paging through the list cannot approve deletion.
func TestRepairPicker(t *testing.T) {
	blocks := []acf.UnpairedTool{{Name: "read_files", ID: "first"}, {Name: "editor", ID: "second", MissingCall: true}, {Name: "editor", ID: "last"}}
	p := RepairPicker("en", blocks)
	p.Update(tea.WindowSizeMsg{Width: 80, Height: 10})
	if view := p.View(); !strings.Contains(view, "Missing result for read_files (first)") || !strings.Contains(view, "Missing call for editor (second)") {
		t.Fatal(view)
	}
	p.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	if view := p.View(); !strings.Contains(view, "(last)") {
		t.Fatal(view)
	}
	p.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !p.Confirmed || p.Index != 0 {
		t.Fatal("Enter must default to exit")
	}
	p = RepairPicker("ru", blocks)
	p.Update(tea.KeyMsg{Type: tea.KeyDown})
	p.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if p.Confirmed {
		t.Fatal("Esc must cancel even on the repair option")
	}
}
