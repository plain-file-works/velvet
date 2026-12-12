// Package chatcompletions implements the OpenAI-compatible Chat Completions protocol.
package chatcompletions

import (
	"bytes"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"

	"velvet/internal/api"
)

// Adapter binds Chat Completions to a connection and can encode offline without credentials.
type Adapter struct {
	Client *http.Client
	URL    string
	Key    string
}

var _ api.Adapter = Adapter{}

// request preserves the field order emitted by Cline's OpenAI-compatible adapter.
type request struct {
	Model               string        `json:"model"`
	MaxTokens           int           `json:"max_tokens,omitempty"`
	ReasoningEffort     string        `json:"reasoning_effort,omitempty"`
	Messages            []message     `json:"messages"`
	Tools               []tool        `json:"tools,omitempty"`
	ToolChoice          string        `json:"tool_choice,omitempty"`
	Stream              bool          `json:"stream"`
	StreamOptions       streamOptions `json:"stream_options"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
}

// streamOptions requests usage in the final streaming chunk when the server supports it.
type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

// message describes a single role entry on the Chat Completions wire.
type message struct {
	Role       string     `json:"role"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Content    any        `json:"content"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
}

// toolCall links a completed function call with its name and original arguments.
type toolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function callFunction `json:"function"`
}

// callFunction is the function payload of a tool call in message history.
type callFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// tool wraps a local function declaration in the Chat Completions schema.
type tool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

// toolFunction describes a local function and its input schema on the wire.
type toolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// part carries text or an image in a user's message.
type part struct {
	Type  string    `json:"type"`
	Text  *string   `json:"text,omitempty"`
	Image *imageURL `json:"image_url,omitempty"`
}

// imageURL carries the native data URL accepted by multimodal models.
type imageURL struct {
	URL string `json:"url"`
}

// Match the o-series and GPT-5 through GPT-9 model IDs recognized by Cline's
// OpenAI-compatible output-budget transform, including provider prefixes.
var reasoningModelID = regexp.MustCompile(`(^|[^a-z0-9])(o[134]|gpt-?[5-9])($|[^a-z0-9])`)

const toolImagePlaceholder = "(see following user message for image)"

// Encode builds the streamed request used by both the sender and the offline export.
func (Adapter) Encode(r api.Request) (json.RawMessage, error) {
	body := request{Model: r.Model, MaxTokens: r.MaxOutputTokens, ReasoningEffort: r.ReasoningEffort,
		Messages: []message{}, Stream: true, StreamOptions: streamOptions{IncludeUsage: true}}
	// The Cline adapter moves the legacy cap to max_completion_tokens for newer OpenAI models.
	if reasoningModelID.MatchString(strings.ToLower(strings.TrimSpace(r.Model))) {
		body.MaxCompletionTokens, body.MaxTokens = body.MaxTokens, 0
	}
	if strings.TrimSpace(r.Instructions) != "" {
		body.Messages = append(body.Messages, message{Role: "system", Content: r.Instructions})
	}
	for _, m := range r.Messages {
		body.Messages = append(body.Messages, messages(m, false)...)
	}
	for _, t := range r.Tools {
		body.Tools = append(body.Tools, tool{Type: "function", Function: toolFunction{
			Name: t.Name, Description: t.Description, Parameters: t.Parameters,
		}})
	}
	if len(body.Tools) > 0 {
		body.ToolChoice = "auto"
	}
	return encode(body)
}

// encode uses compact JSON and keeps characters such as < and & unescaped, as JSON.stringify does.
func encode(v any) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

// messages keeps each tool result with its call and puts related images after the entire result batch.
func messages(m api.Message, estimate bool) []message {
	if len(m.Results) > 0 {
		return toolResults(m.Results, estimate)
	}
	wire := message{Role: m.Role}
	switch {
	case len(m.Images) > 0:
		wire.Content = imageParts(m.Content, estimate)
	case len(m.Calls) > 0 && m.Text == "":
		// Tool-only assistant messages carry explicit null content.
		wire.Content = nil
	case strings.TrimSpace(m.Text) == "" && m.Role == "user":
		wire.Content = "ERROR: EMPTY CONTENT"
	default:
		wire.Content = m.Text
	}
	for _, call := range m.Calls {
		// Cline serializes structured arguments compactly. An invalid argument
		// string remains intact so Velvet can replay the recorded tool failure.
		var compact bytes.Buffer
		arguments := call.Arguments
		if json.Compact(&compact, []byte(arguments)) == nil {
			arguments = compact.String()
		}
		wire.ToolCalls = append(wire.ToolCalls, toolCall{ID: call.ID, Type: "function",
			Function: callFunction{Name: call.Name, Arguments: arguments}})
	}
	return []message{wire}
}

// toolResults keeps tool messages text-only and forwards their images in one synthetic user message.
func toolResults(results []api.ToolResult, estimate bool) []message {
	out := make([]message, 0, len(results)+1)
	var images []api.Image
	for _, result := range results {
		content := result.Text
		if len(result.Images) > 0 {
			// Cline stringifies the text parts after replacing each image with a placeholder.
			parts := []part{{Type: "text", Text: &result.Text}}
			for range result.Images {
				placeholder := toolImagePlaceholder
				parts = append(parts, part{Type: "text", Text: &placeholder})
			}
			text, _ := encode(parts)
			content = string(text)
			images = append(images, result.Images...)
		}
		out = append(out, message{Role: "tool", ToolCallID: result.CallID, Content: content})
	}
	if len(images) > 0 {
		out = append(out, message{Role: "user", Content: imageParts(api.Content{Images: images}, estimate)})
	}
	return out
}

// imageParts creates the ordered text and image content without copying image bytes for estimation.
func imageParts(content api.Content, estimate bool) []part {
	out := make([]part, 0, len(content.Images)+1)
	if content.Text != "" {
		out = append(out, part{Type: "text", Text: &content.Text})
	}
	for _, image := range content.Images {
		url := "data:"
		if !estimate {
			url += image.MIME + ";base64," + image.Base64
		}
		out = append(out, part{Type: "image_url", Image: &imageURL{URL: url}})
	}
	return out
}

// EstimateMessage counts protocol framing and applies the same flat image cost as Responses.
func (Adapter) EstimateMessage(m api.Message) int {
	images := len(m.Images)
	for _, result := range m.Results {
		images += len(result.Images)
	}
	total := images * api.EstimatedImageTokens
	for _, wire := range messages(m, true) {
		data, _ := encode(wire)
		total += api.EstimateText(data)
	}
	return total
}
