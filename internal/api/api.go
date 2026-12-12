// Package api defines the model request and response types shared by provider adapters.
package api

import (
	"context"
	"encoding/json"
	"errors"
)

// Adapter encodes requests for both streaming and offline export. Message costs
// let compaction use the same estimation units as the selected protocol.
type Adapter interface {
	Encode(Request) (json.RawMessage, error)
	Stream(context.Context, json.RawMessage, func(Delta)) (Reply, error)
	EstimateMessage(Message) int
}

// Request describes a model call before protocol-specific encoding.
type Request struct {
	Model, Instructions, ReasoningEffort string
	Messages                             []Message
	Tools                                []Tool
	MaxOutputTokens                      int
	WebSearch, CaptureReasoning          bool
}

// Tool is a function declaration. The application owns execution and approval.
type Tool struct {
	Name, Description string
	Parameters        json.RawMessage
	Strict            bool
}

// Message preserves the boundaries of the journal's text, thinking and tool batches.
type Message struct {
	Role string
	Content
	Calls     []ToolCall
	Results   []ToolResult
	Reasoning []json.RawMessage
	// StoredSummary preserves the original JSON of the ACF user-role handoff.
	// Its role and text are also available above for adapters that encode it differently.
	StoredSummary json.RawMessage
}

// IsUserPrompt identifies the boundary of a human turn, excluding tool results.
func (m Message) IsUserPrompt() bool { return m.Role == "user" && len(m.Results) == 0 }

// Content contains text and optional images resolved from the session archive.
type Content struct {
	Text   string
	Images []Image
}

// Image keeps the media type and base64 bytes separate until protocol encoding.
type Image struct{ MIME, Base64 string }

// ToolCall preserves the provider's call identity and original argument text.
type ToolCall struct{ ID, Name, Arguments string }

// ToolResult carries the output corresponding to one completed tool call.
type ToolResult struct {
	CallID string
	Content
}

// Reply carries a completed response and any opaque reasoning needed for replay.
type Reply struct {
	Text, Model string
	InputTokens int
	Calls       []ToolCall
	Reasoning   []json.RawMessage
}

// Delta carries streamed text or reasoning, including the end of a reasoning block.
type Delta struct {
	Text, Summary string
	SummaryDone   bool
}

// ErrContextOverflow identifies an input rejection eligible for a smaller retry.
var ErrContextOverflow = errors.New("context window exceeded")

// ErrMaxOutputTokens identifies a response that exhausted its output budget.
var ErrMaxOutputTokens = errors.New("max_output_tokens")
