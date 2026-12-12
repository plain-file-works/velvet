package tui

import (
	"encoding/json"
	"velvet/internal/tui/i18n"

	"strconv"
	"strings"

	"velvet/internal/acf"

	"github.com/charmbracelet/x/ansi"
)

// toolHistory builds presentation text once, when a tool result arrives or is replayed.
func toolHistory(name, output string) (brief, full string) {
	// operation is the common display shape for tool results that report individual successes or failures.
	type operation struct {
		Query, Result, Error string
		Success              *bool
	}
	var ops []operation
	// Tools can return either a batch or a single operation. A question's
	// answer is literal text, even if it happens to look like JSON.
	if name != "ask_question" && json.Unmarshal([]byte(output), &ops) != nil {
		var op operation
		if json.Unmarshal([]byte(output), &op) == nil && op.Success != nil {
			ops = []operation{op}
		}
	}
	brief = "▸ " + name
	full = output
	if len(ops) == 0 {
		// Keep errors visible when the tool supplies plain text.
		if strings.HasPrefix(output, "Error:") || output == "Tool batch declined by user." {
			brief += "\n" + output
		}
		return
	}
	var details, failures []string
	for _, op := range ops {
		if op.Success == nil {
			return brief, output
		}
		detail := op.Query + "\n" + op.Result
		if !*op.Success || op.Error != "" {
			reason := op.Error
			if reason == "" {
				reason = "Operation failed"
			}
			detail += "\n" + reason
			failure := "! " + op.Query + " — " + reason
			// Give a brief view of the end of a failed command's output.
			if name == "run_commands" && strings.TrimSpace(op.Result) != "" {
				lines := strings.Split(strings.TrimSpace(op.Result), "\n")
				failure += "\n" + ansi.Truncate(Clean(strings.Join(lines[max(0, len(lines)-3):], "\n")), 300, "…")
			}
			failures = append(failures, failure)
		}
		details = append(details, detail)
	}
	if ops[0].Query != "" && ops[0].Query != name {
		brief += "  " + ansi.Truncate(strings.Join(strings.Fields(Clean(ops[0].Query)), " "), 70, "…")
	}
	if len(ops) > 1 {
		brief += "  (+" + strconv.Itoa(len(ops)-1) + ")"
	}
	if len(failures) > 0 {
		brief += "\n" + strings.Join(failures, "\n")
	}
	return brief, strings.Join(details, "\n\n")
}

// line holds one display entry, including interrupted replies that are excluded from model input.
type Line struct {
	Role, Text          string
	Streaming, Expanded bool
	Pruned              bool
	compact             *string
	images              []acf.Resource
}

// label formats a terminal placeholder, adding pixel dimensions when available.
func imageLabel(r acf.Resource, lang i18n.Language) string {
	if r.Meta.Width == 0 || r.Meta.Height == 0 {
		return lang.T("image_size", r.Name, r.Size)
	}
	return lang.T("image_dimensions", r.Name, r.Meta.Width, r.Meta.Height, r.Size)
}

// HistoryLine formats one stored message for compact and full transcript views.
func HistoryLine(msg acf.Message, resources map[string]acf.Resource) Line {
	role := msg.Role
	entry := Line{Role: role, Text: msg.Content}
	if len(msg.Tools) > 0 {
		brief := entry.Text
		entry.compact = &brief
		for _, call := range msg.Tools {
			entry.Text += "\n" + call.Function.Name + " " + call.Function.Arguments
		}
	}
	for _, id := range msg.Images {
		entry.images = append(entry.images, resources[id])
	}
	return entry
}

// ToolResultLine renders each block separately even when several results share a journal message.
func ToolResultLine(result acf.ToolResult, resources map[string]acf.Resource) Line {
	brief, full := toolHistory(result.Name, result.Content)
	entry := Line{Role: "tool", Text: full, compact: &brief}
	for _, id := range result.Images {
		entry.images = append(entry.images, resources[id])
	}
	return entry
}
