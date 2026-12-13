package acf

import (
	"encoding/json"
	"slices"
)

// UnpairedTool describes one block the user can remove from the active history.
type UnpairedTool struct {
	Name, ID    string
	MissingCall bool
}

// UnpairedTools reports IDs present on only one side of a call/result pair.
// Order and repetition do not affect the match.
func UnpairedTools(messages []Message) []UnpairedTool {
	calls, results := map[string]bool{}, map[string]bool{}
	for _, m := range messages {
		for _, c := range m.Tools {
			calls[c.ID] = true
		}
		for _, r := range m.Results {
			results[r.CallID] = true
		}
	}
	// List every affected block in display order, including partial batches.
	var missing []UnpairedTool
	for _, m := range messages {
		for _, c := range m.Tools {
			if !results[c.ID] {
				missing = append(missing, UnpairedTool{Name: c.Function.Name, ID: c.ID})
			}
		}
		for _, r := range m.Results {
			if !calls[r.CallID] {
				missing = append(missing, UnpairedTool{Name: r.Name, ID: r.CallID, MissingCall: true})
			}
		}
	}
	return missing
}

// RemoveUnpaired publishes one replacement after confirmation. The active
// journal stays locked throughout review and the archived ZIP member is copied as is.
func (s *Archive) RemoveUnpaired(blocks []UnpairedTool) error {
	remove := map[string]bool{}
	for _, b := range blocks {
		remove[b.ID] = true
	}
	next := *s
	next.messages = nil
	for _, line := range s.messages {
		var event messageEvent
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		m := &event.Message
		before := len(m.Tools) + len(m.Results)
		m.Tools = slices.DeleteFunc(m.Tools, func(c ToolCall) bool { return remove[c.ID] })
		m.Results = slices.DeleteFunc(m.Results, func(r ToolResult) bool { return remove[r.CallID] })
		// Keep untouched records verbatim. A message with remaining text,
		// images, reasoning or other tool blocks still belongs in the journal.
		if len(m.Tools)+len(m.Results) != before {
			if len(m.Tools)+len(m.Results)+len(m.Images)+len(m.Reasoning) == 0 && m.Content == "" {
				continue
			}
			line = raw(event)
		}
		next.messages = append(next.messages, line)
	}
	return s.publish(next, nil, nil)
}
