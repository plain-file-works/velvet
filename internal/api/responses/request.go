package responses

import (
	"encoding/json"
	"net/http"

	"velvet/internal/api"
)

// Adapter binds Responses streaming to one endpoint and credential. Encoding
// and estimation also work with its zero value for offline requests.
type Adapter struct {
	Client *http.Client
	URL    string
	Key    string
}

var _ api.Adapter = Adapter{}

// object represents a Responses JSON object with the same key ordering as the original encoder.
type object = map[string]any

// function matches the existing Responses schema and field order for local tool declarations.
type function struct {
	Strict      bool            `json:"strict"`
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Encode builds the Responses body used both on the wire and by the context command.
func (Adapter) Encode(r api.Request) (json.RawMessage, error) {
	// An empty non-nil message slice is used for the request's overhead estimate.
	var input []json.RawMessage
	if r.Messages != nil {
		input = make([]json.RawMessage, 0, len(r.Messages))
	}
	for _, message := range r.Messages {
		input = append(input, messageItems(message, false)...)
	}
	body := object{"model": r.Model, "instructions": r.Instructions, "input": input, "stream": true, "store": false}
	// A summary omits tool declarations and uses the provider's reasoning defaults.
	if r.Tools != nil || r.WebSearch {
		defs := make([]any, 0, len(r.Tools)+1)
		for _, tool := range r.Tools {
			defs = append(defs, function{tool.Strict, "function", tool.Name, tool.Description, tool.Parameters})
		}
		if r.WebSearch {
			defs = append(defs, object{"type": "web_search"})
		}
		body["tools"] = defs
	}
	if r.CaptureReasoning {
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if r.ReasoningEffort != "" {
		body["reasoning"] = object{"effort": r.ReasoningEffort}
	}
	if r.MaxOutputTokens > 0 {
		body["max_output_tokens"] = r.MaxOutputTokens
	}
	return json.Marshal(body)
}

// EstimateMessage keeps the original sum of item costs without encoding image bytes a second time.
func (Adapter) EstimateMessage(m api.Message) int {
	total := 0
	for _, item := range messageItems(m, true) {
		total += api.EstimateJSON(item)
	}
	return total
}

// marshalItem encodes a Responses item built exclusively from strings and known content parts.
func marshalItem(item object) json.RawMessage {
	b, _ := json.Marshal(item)
	return b
}

// messageItems preserves item order for replay and can omit image bytes for estimation.
func messageItems(m api.Message, estimate bool) []json.RawMessage {
	if m.StoredSummary != nil {
		return []json.RawMessage{m.StoredSummary}
	}
	items := append([]json.RawMessage(nil), m.Reasoning...)
	if len(m.Results) > 0 {
		for _, result := range m.Results {
			items = append(items, marshalItem(object{"type": "function_call_output", "call_id": result.CallID, "output": content(result.Content, estimate)}))
		}
		return items
	}
	// A tool-only message expands to calls without an empty text item.
	if m.Text != "" || len(m.Images) > 0 || len(m.Calls) == 0 {
		items = append(items, marshalItem(object{"role": m.Role, "content": content(m.Content, estimate)}))
	}
	for _, call := range m.Calls {
		items = append(items, marshalItem(object{"type": "function_call", "name": call.Name, "arguments": call.Arguments, "call_id": call.ID}))
	}
	return items
}

// content uses a string for plain text and typed parts for image-bearing input.
func content(c api.Content, estimate bool) any {
	if len(c.Images) == 0 {
		return c.Text
	}
	parts := make([]object, 0, len(c.Images)+1)
	if c.Text != "" {
		parts = append(parts, object{"type": "input_text", "text": c.Text})
	}
	for _, image := range c.Images {
		// The estimator replaces the entire data URL with a flat token count.
		url := "data:"
		if !estimate {
			url += image.MIME + ";base64," + image.Base64
		}
		parts = append(parts, object{"type": "input_image", "image_url": url})
	}
	return parts
}
