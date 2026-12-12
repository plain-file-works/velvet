package acf

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"time"
)

// Archive owns the locked ZIP and both journals used for atomic replacements.
// Optional instructions are read when opening the archive and preserved as ZIP members.
type Archive struct {
	path, projectDir           string
	file                       *os.File
	systemPromptOverride       *string
	conversationRules          string
	lastUserID, partialEventID string
	messages, archived         []json.RawMessage
	streaming, keepFullHistory bool
	historyPending             bool
}

// Event contains one decoded journal entry. Archived entries are for display.
type Event struct {
	Message     *Record
	Compaction  *Compaction
	Resource    *Resource
	Interrupted string
	Archived    bool
}

// Compaction holds a synthetic user message. Covered is the cut size before
// publication and is zero on disk because the source left conversation.jsonl.
type Compaction struct {
	Message json.RawMessage `json:"message"`
	Covered int             `json:"covered"`
}

// Record wraps a message with its local identity, timestamp.
type Record struct {
	Message Message `json:"message"`
	ID      string  `json:"id"`
	Created string  `json:"created_at"`
	Model   string  `json:"model,omitempty"`
}

// Message holds the content and reasoning of one journal entry. Calls belong to an
// assistant message, and the matching results belong to the following user message.
type Message struct {
	Role, Content string
	Images        []string
	Tools         []ToolCall
	Results       []ToolResult
	Reasoning     []json.RawMessage
}

// IsUserPrompt distinguishes a person's input from a user-role batch of tool results.
func (m Message) IsUserPrompt() bool {
	return m.Role == "user" && len(m.Results) == 0
}

// Function holds the model's tool name and arguments for dispatch.
type Function struct {
	Name, Arguments string
}

// ToolCall carries the provider call ID used to match its result during replay.
type ToolCall struct {
	ID       string
	Function Function
}

// ToolResult holds the text and archive image references returned by one tool call.
type ToolResult struct {
	CallID, Name, Content string
	Images                []string
}

// Resource describes an image. Its journal, ID and MIME type locate the ZIP
// member.
type Resource struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Name   string `json:"filename"`
	MIME   string `json:"media_type"`
	Size   int    `json:"byte_size"`
	Source struct {
		Type string `json:"type"`
	} `json:"source"`
	Meta struct {
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"meta"`
	archived bool
}

// Attachment pairs a resource description with the bytes to write on the next archive save.
type Attachment struct {
	Info Resource
	Data []byte
}

// part represents a typed block in message content. Tool results may contain
// nested text and resource references.
type part struct {
	Type       string          `json:"type"`
	Text       string          `json:"text,omitempty"`
	ResourceID string          `json:"resource_id,omitempty"`
	ID         string          `json:"id,omitempty"`
	ToolUseID  string          `json:"tool_use_id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Input      json.RawMessage `json:"input,omitempty"`
	Content    json.RawMessage `json:"content,omitempty"`
}

// blockContent builds the ordered text and attachment blocks for a message or result.
func blockContent(text string, images []string) []part {
	var parts []part
	if text != "" {
		parts = append(parts, part{Type: "text", Text: text})
	}
	for _, id := range images {
		parts = append(parts, part{Type: "resource_ref", ResourceID: id})
	}
	return parts
}

// toolInput encodes ordinary arguments as a compact object and preserves invalid
// arguments as a string so a failed call can still be recorded.
func toolInput(arguments string) json.RawMessage {
	if strings.HasPrefix(strings.TrimSpace(arguments), "{") {
		if normalized, err := json.Marshal(json.RawMessage(arguments)); err == nil {
			return normalized
		}
	}
	return raw(arguments)
}

// ReplayArguments gives requests the same argument string before and after archive replay.
func (fn Function) ReplayArguments() string {
	input := toolInput(fn.Arguments)
	if input[0] == '{' {
		return string(input)
	}
	return fn.Arguments
}

// MarshalJSON keeps role and content first. Tool batches use content blocks
// so each call or result retains its identity within its own message.
func (m Message) MarshalJSON() ([]byte, error) {
	var content any = m.Content
	if len(m.Images)+len(m.Tools)+len(m.Results) > 0 {
		parts := blockContent(m.Content, m.Images)
		for _, call := range m.Tools {
			parts = append(parts, part{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: toolInput(call.Function.Arguments)})
		}
		for _, result := range m.Results {
			var output any = result.Content
			if len(result.Images) > 0 {
				output = blockContent(result.Content, result.Images)
			}
			parts = append(parts, part{Type: "tool_result", ToolUseID: result.CallID, Name: result.Name, Content: raw(output)})
		}
		content = parts
	}
	return json.Marshal(struct {
		Role      string            `json:"role"`
		Content   any               `json:"content"`
		Reasoning []json.RawMessage `json:"reasoning,omitempty"`
	}{m.Role, content, m.Reasoning})
}

// decodeContent accepts scalar text and ordered multipart content.
func decodeContent(data json.RawMessage) (string, []part, error) {
	if len(data) > 0 && data[0] == '"' {
		var text string
		err := json.Unmarshal(data, &text)
		return text, nil, err
	}
	var parts []part
	err := json.Unmarshal(data, &parts)
	return "", parts, err
}

// appendContent restores text and archive references shared by messages and tool results.
func appendContent(p part, text *string, images *[]string) bool {
	switch p.Type {
	case "text":
		*text += p.Text
	case "resource_ref":
		*images = append(*images, p.ResourceID)
	default:
		return false
	}
	return true
}

// decodeResult restores a single result, including image references nested in the block.
func decodeResult(p part) (ToolResult, error) {
	text, parts, err := decodeContent(p.Content)
	result := ToolResult{CallID: p.ToolUseID, Name: p.Name, Content: text}
	if err != nil {
		return result, err
	}
	for _, child := range parts {
		if !appendContent(child, &result.Content, &result.Images) {
			return result, errors.New("unsupported tool result content")
		}
	}
	return result, nil
}

// UnmarshalJSON restores tool blocks separately from visible text and archive references.
func (m *Message) UnmarshalJSON(b []byte) error {
	var v struct {
		Role      string
		Content   json.RawMessage
		Reasoning []json.RawMessage
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	text, parts, err := decodeContent(v.Content)
	if err != nil {
		return err
	}
	*m = Message{Role: v.Role, Content: text, Reasoning: v.Reasoning}
	for _, p := range parts {
		switch p.Type {
		case "tool_use":
			args := string(p.Input)
			if len(args) > 0 && args[0] == '"' {
				if err := json.Unmarshal(p.Input, &args); err != nil {
					return err
				}
			}
			if p.ID == "" || p.Name == "" || len(p.Input) == 0 {
				return errors.New("incomplete tool use block")
			}
			m.Tools = append(m.Tools, ToolCall{ID: p.ID, Function: Function{Name: p.Name, Arguments: args}})
		case "tool_result":
			result, err := decodeResult(p)
			if err != nil {
				return err
			}
			if result.CallID == "" || result.Name == "" {
				return errors.New("incomplete tool result block")
			}
			m.Results = append(m.Results, result)
		default:
			if !appendContent(p, &m.Content, &m.Images) {
				return errors.New("unsupported message content")
			}
		}
	}
	return nil
}

// appendMessage writes the readable message first, followed by its existing journal metadata.
func (s *Archive) appendMessage(m Record) {
	event := struct {
		Record
		EventID string `json:"event_id"`
		Type    string `json:"type"`
	}{m, NewID(), "message"}
	s.messages = append(s.messages, raw(event))
}

// appendEvent appends one encoded event in journal order. The caller
// chooses when to publish it.
func (s *Archive) appendEvent(kind string, record any, eventID string) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw(record), &fields); err != nil {
		panic(err)
	}
	fields["type"] = raw(kind)
	fields["event_id"] = raw(eventID)
	s.messages = append(s.messages, raw(fields))
}

// Checkpoint publishes the accumulated assistant text as a recoverable interruption. Successive
// deltas replace that provisional event using the same event ID.
func (s *Archive) Checkpoint(text string) error {
	next := s.nextSnapshot()
	if !s.streaming {
		next.partialEventID = NewID()
	}
	next.appendEvent("annotation", map[string]any{"message_id": s.lastUserID, "annotations": map[string]any{"interrupted_text": text}}, next.partialEventID)
	next.streaming = true
	return s.publish(next, nil, nil)
}

// raw marshals internally constructed values. A marshal failure here indicates an unsupported
// value supplied by the caller.
func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// NewID returns an identifier for a journal event, message or resource.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// NewRecord creates the envelope for a completed message.
func NewRecord(m Message, model string) Record {
	return Record{ID: NewID(), Created: time.Now().UTC().Format(time.RFC3339Nano), Model: model, Message: m}
}

// EndStream keeps the most recent checkpoint as an interruption.
func (s *Archive) EndStream() bool {
	active := s.streaming
	s.streaming = false
	return active
}

// Commit publishes attachments and their messages in one snapshot.
func (s *Archive) Commit(records []Record, attachments []Attachment) error {
	next := s.nextSnapshot()
	for _, a := range attachments {
		next.appendEvent("resource", a.Info, NewID())
	}
	for _, m := range records {
		next.appendMessage(m)
		// A later interruption belongs to the prompt that started the turn.
		if m.Message.IsUserPrompt() {
			next.lastUserID = m.ID
		}
	}
	return s.publish(next, attachments, nil)
}

// nextSnapshot stages a replacement without overwriting the current checkpoint on failure.
func (s *Archive) nextSnapshot() Archive {
	next := *s
	if s.streaming {
		next.messages = slices.Clip(s.messages[:len(s.messages)-1])
		next.streaming = false
	}
	return next
}

// publish adopts the new descriptor once the replacement is visible, including when
// the subsequent directory sync reports an error.
func (s *Archive) publish(next Archive, attachments []Attachment, changes memberChanges) error {
	err := next.save(attachments, changes)
	if next.file != s.file {
		*s = next
	}
	return err
}
