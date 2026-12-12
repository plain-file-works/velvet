package tui

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"velvet/internal/tui/i18n"

	"velvet/internal/acf"

	"github.com/charmbracelet/x/ansi"
)

// Escape invisible characters in model-controlled arguments before showing them for approval.
func reviewText(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// reviewArguments renders common payloads directly and preserves all fields of other calls.
func reviewArguments(f acf.Function) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(f.Arguments), &fields)
	switch f.Name {
	case "run_commands":
		var commands []string
		if len(fields) == 1 && json.Unmarshal(fields["commands"], &commands) == nil && len(commands) > 0 {
			for i, cmd := range commands {
				commands[i] = "$ " + cmd
			}
			return strings.Join(commands, "\n\n")
		}
	case "apply_patch":
		var patch string
		if (len(fields) == 1 && json.Unmarshal(fields["input"], &patch) == nil) || json.Unmarshal([]byte(f.Arguments), &patch) == nil {
			return patch
		}
	case "editor":
		var parts []string
		for _, key := range []string{"path", "insert_line", "old_text", "new_text"} {
			v, ok := fields[key]
			if !ok {
				continue
			}
			delete(fields, key)
			value := string(v)
			var text string
			if value != "null" && json.Unmarshal(v, &text) == nil {
				value = text
			}
			parts = append(parts, key+":\n"+value)
		}
		if len(fields) == 0 && len(parts) > 0 {
			return strings.Join(parts, "\n\n")
		}
	}
	return f.Arguments
}

// ReviewPageSize returns the available review rows per page after reserving room for controls and panel padding.
func ReviewPageSize(height int) int {
	if height < 12 {
		// Short terminals use the unpadded layout.
		return max(1, height-4)
	}
	return max(1, height-10)
}

// Approval pins the actions below a scrollable preview and fills spare space with the chat.
func Approval(w, height int, dir string, calls []acf.ToolCall, offset *int, decline bool, history HistoryFrame, lang i18n.Language) string {
	body := []string{lang.T("directory", reviewText(dir))}
	for i, c := range calls {
		body = append(body, "")
		name := c.Function.Name
		if len(calls) > 1 || (name != "run_commands" && name != "apply_patch" && name != "editor") {
			body = append(body, fmt.Sprintf("%d. %s", i+1, reviewText(name)))
		}
		body = append(body, reviewText(reviewArguments(c.Function)))
	}
	indent := strings.Repeat(" ", min(2, max(0, w-1)))
	inner := max(1, w-len(indent))
	rows := strings.Split(ansi.Hardwrap(strings.Join(body, "\n"), inner, true), "\n")
	// Clamp the review offset to the preview's available rows.
	h := min(ReviewPageSize(height), len(rows))
	*offset = min(*offset, len(rows)-h)
	padding := 0
	if height >= 12 {
		padding = 1
	}
	// The preview and four fixed control rows take priority over recent chat.
	// The expanded layout adds five rows of padding.
	available := max(0, height-h-4-5*padding)
	contextRows, _ := history.window(0, available, true)
	out := make([]string, available-len(contextRows))
	for _, row := range contextRows {
		out = append(out, row.text)
	}
	title := lang.T("allow_actions")
	if len(calls) == 1 {
		switch calls[0].Function.Name {
		case "run_commands":
			title = lang.T("run_commands")
			var args struct{ Commands []string }
			if json.Unmarshal([]byte(calls[0].Function.Arguments), &args) == nil && len(args.Commands) == 1 {
				title = lang.T("run_command")
			}
		case "apply_patch":
			title = lang.T("apply_patch")
		case "editor":
			title = lang.T("edit_file")
		}
	}
	blank := ComposerRow("", w)
	if padding > 0 {
		out = append(out, blank)
	}
	out = append(out, ComposerRow(indent+ansi.Truncate(title, inner, "…"), w))
	if padding > 0 {
		out = append(out, blank)
	}
	for _, row := range rows[*offset : *offset+h] {
		out = append(out, ComposerRow(indent+row, w))
	}
	if padding > 0 {
		out = append(out, blank, blank)
	}
	for i, label := range []string{lang.T("approve_once"), lang.T("decline")} {
		out = append(out, choiceRow(label, (i == 1) == decline, w))
	}
	if padding > 0 {
		out = append(out, blank)
	}
	return strings.Join(append(out, ControlRow(indent+strings.Join([]string{Hint("Enter", lang.T("select")), Hint("F5", lang.T("approve_hint")), Hint("Esc", lang.T("decline_hint")), Hint("PgUp/PgDn", lang.T("scroll"))}, "   "), w)), "\n")
}
