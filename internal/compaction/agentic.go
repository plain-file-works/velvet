package compaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"

	"velvet/internal/api"
)

// Agentic asks the active provider for a text handoff. Generate only returns completed text.
type Agentic struct {
	Generate func(context.Context, string, string) (string, error)
}

const systemPrompt = "Summarize the provided coding session into a concise continuation note with detailed next steps."
const template = `Summarize this session for continuation. Be concise and factual.

## Goal
One sentence: what is being built or fixed.

## State
- Done: completed steps
- In Progress: current work
- Blocked: blockers or open questions

## Highlights
Key technical choices or notable findings (omit if none).

## Next
Immediate next steps.

## Files
Read: %s
Edited: %s`

// files collects distinct read and edited paths to carry into the summary.
type files struct{ read, edited []string }

// list renders a path list for the summary prompt, with an explicit marker when it is empty.
func list(paths []string) string {
	if len(paths) == 0 {
		return "none"
	}
	return strings.Join(paths, ", ")
}

// request builds the summarizer input from file activity, previous handoff text, and newly covered history.
func (f files) request(previous, conversation string) string {
	text := fmt.Sprintf(template, list(f.read), list(f.edited))
	if previous != "" {
		text += "\n\nPrevious summary:\n" + previous
	}
	return text + "\n\nConversation:\n" + conversation
}

// describe emits the existing summary lines for a message without exposing images or reasoning payloads.
func describe(m api.Message, f *files) []string {
	var lines []string
	for range m.Reasoning {
		lines = append(lines, "[Bot thinking]: [redacted]")
	}
	if len(m.Results) > 0 {
		for _, result := range m.Results {
			text := describeContent(result.Content)
			units := utf16.Encode([]rune(text))
			// Keep at most 2000 UTF-16 units of each result in the summary request.
			if len(units) > 2000 {
				text = string(utf16.Decode(units[:2000])) + fmt.Sprintf("\n...[truncated %d chars]", len(units)-2000)
			}
			lines = append(lines, "[Tool result]: "+text)
		}
		return lines
	}
	// A tool-only assistant message yields just its calls, as in the main request.
	if m.Text != "" || len(m.Images) > 0 || len(m.Calls) == 0 {
		label := "[Bot]: "
		if m.Role == "user" {
			label = "[User]: "
		}
		lines = append(lines, label+describeContent(m.Content))
	}
	for _, call := range m.Calls {
		lines = append(lines, describeCall(call, f))
	}
	return lines
}

// describeCall records file activity and renders the complete tool arguments for the summarizer.
func describeCall(call api.ToolCall, f *files) string {
	var args struct {
		Path  string
		Files []struct{ Path string }
	}
	_ = json.Unmarshal([]byte(call.Arguments), &args)
	var paths *[]string
	switch call.Name {
	case "read_files":
		paths = &f.read
	case "editor", "apply_patch":
		paths = &f.edited
	}
	if paths != nil {
		// add keeps each nonempty path once in its first-seen order.
		add := func(s string) {
			if s != "" && !slices.Contains(*paths, s) {
				*paths = append(*paths, s)
			}
		}
		add(args.Path)
		for _, v := range args.Files {
			add(v.Path)
		}
	}
	return "[Bot tool calls]: " + call.Name + "(" + call.Arguments + ")"
}

// describeContent passes image types to the text-only summarizer without embedding image bytes.
func describeContent(content api.Content) string {
	var lines []string
	if content.Text != "" {
		lines = append(lines, content.Text)
	}
	for _, image := range content.Images {
		lines = append(lines, "[image:"+image.MIME+"]")
	}
	return strings.Join(lines, "\n")
}

// Compact folds older input into the previous summary and returns a user-role handoff for the next model request.
func (a Agentic) Compact(ctx context.Context, previous, prefix []api.Message, limit int) ([]api.Message, error) {
	var summary string
	// Recover the previous handoff as text. The next summarizer request gets
	// its own wrapper around that text and the newly covered history.
	if len(previous) > 0 {
		summary = strings.TrimPrefix(previous[0].Text, "Context summary:\n\n")
	}
	var f files
	lines := make([]string, 0, len(prefix))
	for _, p := range prefix {
		lines = append(lines, describe(p, &f)...)
	}
	remaining := []rune(strings.Join(lines, "\n\n"))
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Use 90% of the input budget, then account for the instructions,
		// file list, previous summary, and an allowance for request framing.
		available := limit*9/10 - api.EstimateText([]byte(systemPrompt+f.request(summary, ""))) - 32
		if available < 1 {
			return nil, errors.New("summary and instructions exceed the input budget")
		}
		// Start with three code points per estimated token. Some code points
		// occupy two UTF-16 units, so recheck the estimate and shrink the chunk
		// at rune boundaries until it fits. A single rune costs one estimated
		// token, so the loop stops before the nonempty chunk can reach zero.
		end := min(len(remaining), available*3)
		for api.EstimateText([]byte(string(remaining[:end]))) > available {
			end /= 2
		}
		next, err := a.Generate(ctx, systemPrompt, f.request(summary, string(remaining[:end])))
		if err != nil {
			return nil, err
		}
		summary = strings.TrimSpace(next)
		if summary == "" {
			return nil, errors.New("model returned an empty summary")
		}
		// Use this chunk's summary as the handoff for the next one.
		remaining = remaining[end:]
	}
	// Keep the file list available when the generated summary omitted it.
	if !slices.ContainsFunc(strings.Split(summary, "\n"), func(s string) bool { return strings.EqualFold(s, "## Files") }) {
		summary += "\n\n## Files\nRead:\n- " + strings.Join(defaultList(f.read), "\n- ") + "\nModified:\n- " + strings.Join(defaultList(f.edited), "\n- ")
	}
	return []api.Message{Summary("Context summary:\n\n" + summary)}, nil
}

// Summary builds the existing user-role handoff and its canonical ACF JSON.
func Summary(text string) api.Message {
	stored, _ := json.Marshal(map[string]string{"role": "user", "content": text})
	return api.Message{Role: "user", Content: api.Content{Text: text}, StoredSummary: stored}
}

// defaultList supplies an explicit empty-list item for the generated Files section.
func defaultList(paths []string) []string {
	if len(paths) == 0 {
		return []string{"none"}
	}
	return paths
}
