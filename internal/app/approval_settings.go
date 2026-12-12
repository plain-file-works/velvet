package app

import (
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"velvet/internal/tui"
)

// approvalGroups maps each settings checkbox to the tools it controls.
var approvalGroups = []struct {
	label string
	tools []string
}{
	{"allow_read", []string{"read_files"}},
	{"allow_search", []string{"search_codebase"}},
	{"allow_edit", []string{"editor", "apply_patch"}},
	{"allow_shell", []string{"run_commands"}},
	{"allow_web", []string{"fetch_web_content"}},
}

// Changes are staged until Enter confirms them. Esc discards the entire edit.
type approvalSettings struct {
	tui.Picker
	mode    approvalMode
	allowed *[]string
}

// newApprovalSettings starts an editable copy of the approval choices with the current mode selected.
func newApprovalSettings(cfg config) *approvalSettings {
	p := &approvalSettings{mode: cfg.Approvals, allowed: cfg.AutoApprove}
	p.Lang = cfg.Language
	p.Title = p.Lang.T("settings") + " / " + p.Lang.T("approvals")
	p.refresh()
	switch p.mode {
	case approveByPolicy:
		p.Index = 1
	case approveAll:
		p.Index = len(p.Choices) - 1
	}
	return p
}

// refresh rebuilds the mode rows and the tool-category checkboxes from the staged choices.
func (p *approvalSettings) refresh() {
	p.Choices = nil
	for _, mode := range []approvalMode{"", approveByPolicy, approveAll} {
		marker := "( ) "
		if mode == p.mode {
			marker = "(●) "
		}
		p.Choices = append(p.Choices, marker+mode.label(p.Lang))
		// The two other modes need only their radio rows.
		if mode != approveByPolicy || p.mode != mode {
			continue
		}
		for _, group := range approvalGroups {
			count := 0
			for _, name := range group.tools {
				if slices.Contains(allowedTools(p.allowed), name) {
					count++
				}
			}
			box := "[ ]"
			// A saved policy can enable only part of a grouped checkbox.
			if count == len(group.tools) {
				box = "[✓]"
			} else if count > 0 {
				box = "[-]"
			}
			p.Choices = append(p.Choices, "    "+box+" "+p.Lang.T(group.label))
		}
	}
	p.Footer = strings.Join([]string{tui.Hint("↑/↓", p.Lang.T("select")), tui.Hint("Space", p.Lang.T("toggle")), tui.Hint("Enter", p.Lang.T("save")), tui.Hint("Esc", p.Lang.T("cancel"))}, "   ")
}

// View reserves room for the shell-permission hint so highlighting that category leaves the rows in place.
func (p *approvalSettings) View() string {
	p.ReserveNote = p.mode == approveByPolicy
	p.Note = ""
	// The two radio rows precede the categories, and Full access follows them.
	if p.mode == approveByPolicy && p.Index >= 2 && p.Index < len(p.Choices)-1 && approvalGroups[p.Index-2].label == "allow_shell" {
		p.Note = p.Lang.T("allow_shell_note")
	}
	return p.Picker.View()
}

// Update stages mode and category changes and lets the picker handle navigation. Enter confirms after the user can inspect the selected policy.
func (p *approvalSettings) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	key, ok := msg.(tea.KeyMsg)
	if !ok || (key.String() != " " && key.Type != tea.KeyEnter) {
		_, cmd := p.Picker.Update(msg)
		return p, cmd
	}
	previous := p.mode
	switch p.Index {
	case 0:
		p.mode = ""
	case 1:
		p.mode = approveByPolicy
	case len(p.Choices) - 1:
		p.mode = approveAll
	default:
		if key.Type != tea.KeyEnter {
			group := approvalGroups[p.Index-2].tools
			current := allowedTools(p.allowed)
			next := make([]string, 0, len(current))
			for _, name := range current {
				if !slices.Contains(group, name) {
					next = append(next, name)
				}
			}
			if !allAllowed(current, group) {
				next = append(next, group...)
			}
			p.allowed = &next
		}
	}
	p.refresh()
	// Full access moves when the category rows open or close.
	if p.mode == approveAll {
		p.Index = len(p.Choices) - 1
	}
	// The first Enter on Auto approve opens its categories for inspection.
	if key.Type == tea.KeyEnter && !(p.mode == approveByPolicy && previous != p.mode) {
		p.Confirmed = true
		return p, tea.Quit
	}
	return p, nil
}

// allAllowed reports whether a category is fully enabled, which determines whether a toggle clears it.
func allAllowed(current, group []string) bool {
	for _, name := range group {
		if !slices.Contains(current, name) {
			return false
		}
	}
	return true
}
