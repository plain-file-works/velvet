package app

import (
	"slices"
	"velvet/internal/acf"
	"velvet/internal/tui/i18n"
)

// The zero value asks before execution, including when no preference has been saved.
type approvalMode string

const (
	approveByPolicy approvalMode = "auto"
	approveAll      approvalMode = "full"
)

// label renders the saved approval mode in the current UI language.
func (mode approvalMode) label(lang i18n.Language) string {
	switch mode {
	case approveByPolicy:
		return lang.T("auto")
	case approveAll:
		return lang.T("full")
	default:
		return lang.T("ask")
	}
}

// A missing option preserves the original defaults. An explicit empty list allows none.
func allowedTools(configured *[]string) []string {
	if configured != nil {
		return *configured
	}
	return []string{"read_files", "search_codebase", "fetch_web_content"}
}

// needsReview checks the whole batch before dispatch. A question already waits
// for the user's answer, while every other tool must pass the active policy.
func (mode approvalMode) needsReview(calls []acf.ToolCall, configured *[]string) bool {
	if mode == approveAll {
		return false
	}
	allowed := allowedTools(configured)
	for _, call := range calls {
		name := call.Function.Name
		if name != "ask_question" && (mode != approveByPolicy || !slices.Contains(allowed, name)) {
			return true
		}
	}
	return false
}
