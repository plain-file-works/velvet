package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/compaction"
	"velvet/internal/tui"
)

// obj is the JSON object used for event envelopes and provider input items with different shapes.
type obj = map[string]any

// raw marshals internally constructed values. A marshal failure here indicates an unsupported
// value supplied by the caller.
func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// record derives display and replay entries from a completed message without writing a journal
// event.
func (s *session) record(m acf.Record) {
	s.turns = append(s.turns, m.Message)
	s.displayMessage(m.Message)
}

// displayMessage renders messages from either journal without adding context.
func (s *session) displayMessage(msg acf.Message) {
	// Preserve individual result rows in the UI while counting the batch once for compaction.
	if len(msg.Results) > 0 {
		for _, result := range msg.Results {
			s.lines = append(s.lines, tui.ToolResultLine(result, s.resources))
		}
		return
	}
	s.lines = append(s.lines, tui.HistoryLine(msg, s.resources))
}

// interrupt preserves visible text after cancellation or failure without adding a model turn.
func (s *session) interrupt(text string) error {
	if text == "" {
		return nil
	}
	if err := s.file.SaveInterruption(text); err != nil {
		return err
	}
	s.lines = append(s.lines, tui.Line{Role: "interrupted", Text: text})
	return nil
}

// commitMessages publishes a reply or tool batch together with any following
// user input or loop notices, preserving each as a separate message.
func (s *session) commitMessages(records []acf.Record, attachments []acf.Attachment, following ...string) error {
	for _, text := range following {
		records = append(records, acf.NewRecord(acf.Message{Role: "user", Content: text}, ""))
	}
	return s.commitAt(records, attachments, s.file.LastWorkingDir())
}

// commitAt updates replay and display only after the ZIP replacement succeeds.
func (s *session) commitAt(records []acf.Record, attachments []acf.Attachment, dir string) error {
	if err := s.file.CommitAt(records, attachments, dir); err != nil {
		return err
	}
	for _, attachment := range attachments {
		s.resources[attachment.Info.ID] = attachment.Info
	}
	for _, record := range records {
		s.record(record)
	}
	return nil
}

// assistantMessage saves the completed response using the same record shape as a tool request.
func (s *session) assistantMessage(a api.Reply, following ...string) error {
	record := acf.NewRecord(assistantRecord(a, nil), a.Model)
	return s.commitMessages([]acf.Record{record}, nil, following...)
}

// assistantRecord preserves opaque replay data alongside the text and approved tool calls.
func assistantRecord(a api.Reply, calls []acf.ToolCall) acf.Message {
	return acf.Message{Role: "assistant", Content: a.Text, Tools: calls, Reasoning: a.Reasoning}
}

// inputContent resolves archive references into text and image data for the API adapter.
func (s *session) inputContent(text string, images []string) (api.Content, error) {
	content := api.Content{Text: text}
	for _, id := range images {
		r := s.resources[id]
		data, err := s.file.ReadImage(r)
		if err != nil {
			return api.Content{}, err
		}
		content.Images = append(content.Images, api.Image{MIME: r.MIME, Base64: base64.StdEncoding.EncodeToString(data)})
	}
	return content, nil
}

// inputFor restores common API messages while keeping each journal message intact.
func (s *session) inputFor() ([]api.Message, error) {
	var input []api.Message
	for _, msg := range s.turns {
		m := api.Message{Role: msg.Role, Reasoning: msg.Reasoning}
		content, err := s.inputContent(msg.Content, msg.Images)
		if err != nil {
			return nil, err
		}
		m.Content = content
		for _, result := range msg.Results {
			content, err := s.inputContent(result.Content, result.Images)
			if err != nil {
				return nil, err
			}
			m.Results = append(m.Results, api.ToolResult{CallID: result.CallID, Content: content})
		}
		for _, call := range msg.Tools {
			m.Calls = append(m.Calls, api.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.ReplayArguments()})
		}
		input = append(input, m)
	}
	return input, nil
}

// compactWindow restores the leading summary. The messages it covered have
// already left the active journal, so the next cut starts at zero.
func (s *session) compactWindow() compaction.Window {
	if s.summary == nil {
		return compaction.Window{}
	}
	// ACF validates the user-role summary when reading the archive. Preserve the original JSON for replay.
	var msg struct{ Role, Content string }
	_ = json.Unmarshal(s.summary.Message, &msg)
	return compaction.Restore(compaction.Checkpoint{Replacement: []api.Message{{
		Role: msg.Role, Content: api.Content{Text: msg.Content}, StoredSummary: s.summary.Message,
	}}})
}

// saveCompaction commits the summary before it is sent and reports how many
// messages left the active journal in that commit.
func (s *session) saveCompaction(checkpoint compaction.Checkpoint) (int, error) {
	if len(checkpoint.Replacement) != 1 {
		return 0, errors.New("expected one compaction summary message")
	}
	saved := acf.Compaction{Message: checkpoint.Replacement[0].StoredSummary, Covered: checkpoint.Covered}
	published, removed, err := s.file.CommitCompaction(saved)
	if !published {
		return 0, err
	}
	return removed, errors.Join(err, s.refreshHistory())
}

// refreshHistory rebuilds the UI and request together after a journal replacement.
func (s *session) refreshHistory() error {
	view := session{resources: make(map[string]acf.Resource)}
	if e := s.file.Replay(view.visit); e != nil {
		return e
	}
	s.turns, s.summary, s.lines, s.resources = view.turns, view.summary, view.lines, view.resources
	if s.summary != nil && s.file.HistoryPending() {
		s.lines[0].Pruned = false
	}
	return nil
}

// recordCompaction saves the active summary and renders it after any
// archived display lines. A leading display row means the old history was pruned.
func (s *session) recordCompaction(saved *acf.Compaction) {
	s.summary = saved
	var msg struct{ Content string }
	_ = json.Unmarshal(saved.Message, &msg)
	s.lines = append(s.lines, tui.Line{Role: "compaction", Text: strings.TrimPrefix(msg.Content, "Context summary:\n\n"), Pruned: len(s.lines) == 0})
}

// session holds the active archive and the application's display and API views.
type session struct {
	path      string
	file      *acf.Archive
	turns     []acf.Message
	summary   *acf.Compaction
	lines     []tui.Line
	resources map[string]acf.Resource
}

// openSession restores the active context and display while acquiring the ZIP
// lock. The UI loads archived events separately.
func openSession(path string) (*session, error) {
	return loadSession(path, acf.OpenActive)
}

// loadSession reconstructs the active context from the selected ZIP reader.
func loadSession(path string, open func(string, func(acf.Event)) (*acf.Archive, error)) (*session, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	s := &session{path: path, resources: map[string]acf.Resource{}}
	file, err := open(path, s.visit)
	if err != nil {
		return nil, err
	}
	s.file = file
	if s.summary != nil && file.HistoryPending() {
		// A summary leads the active journal even when older display rows
		// have not arrived yet.
		s.lines[0].Pruned = false
	}
	return s, nil
}

// visit adds a journal event to the current display and request views.
func (s *session) visit(ev acf.Event) {
	switch {
	case ev.Resource != nil:
		s.resources[ev.Resource.ID] = *ev.Resource
	case ev.Compaction != nil:
		s.recordCompaction(ev.Compaction)
	case ev.Message != nil:
		// Rebuild visible reasoning from its saved text when reopening or
		// replaying after compaction. Live rendering already uses stream deltas.
		s.recordReasoning(ev.Message.Message.Reasoning)
		if ev.Archived {
			s.displayMessage(ev.Message.Message)
		} else {
			s.record(*ev.Message)
		}
	default:
		s.lines = append(s.lines, tui.Line{Role: "interrupted", Text: ev.Interrupted})
	}
}

// recordReasoning restores a message's rendered reasoning from text summaries.
// Opaque reasoning items stay in the model input without a display row.
func (s *session) recordReasoning(items []json.RawMessage) {
	var text []string
	for _, item := range items {
		var reasoning struct{ Summary []struct{ Type, Text string } }
		if json.Unmarshal(item, &reasoning) != nil {
			continue
		}
		for _, part := range reasoning.Summary {
			if part.Type == "summary_text" && part.Text != "" {
				text = append(text, part.Text)
			}
		}
	}
	if len(text) > 0 {
		s.lines = append(s.lines, tui.Line{Role: "reasoning", Text: strings.Join(text, "\n")})
	}
}
