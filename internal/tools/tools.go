// Package tools defines and dispatches the functions offered to the model.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
)

// Image carries the source name, MIME type and original bytes of an image returned by a tool.
type Image struct {
	Path, MIME string
	Data       []byte
}

// Result carries model-visible text and optional images that the caller must persist before
// continuing the conversation.
type Result struct {
	// Failed marks handler errors only. Reports may contain individual operation failures.
	Failed bool `json:"-"`
	Text   string
	Images []Image
}

// Tool pairs the provider-facing function schema with a local handler excluded from JSON
// serialization.
type Tool struct {
	Strict      bool                                                           `json:"strict"`
	Type        string                                                         `json:"type"`
	Name        string                                                         `json:"name"`
	Description string                                                         `json:"description"`
	Parameters  json.RawMessage                                                `json:"parameters"`
	Run         func(context.Context, string, json.RawMessage) (Result, error) `json:"-"`
}

// Available supplies both the API request definitions and the local dispatch table.
var Available = []Tool{readFiles, runCommands, searchCodebase, editor, applyPatch, fetchWebContent, askQuestion}

// Execute dispatches by the advertised tool name and converts handler failures into text the model
// can receive as a tool result.
func Execute(ctx context.Context, dir, name, args string) Result {
	for _, tool := range Available {
		if tool.Name == name {
			result, err := tool.Run(ctx, dir, json.RawMessage(args))
			if err != nil {
				return Result{Failed: true, Text: fmt.Sprintf("Error: %v", err)}
			}
			return result
		}
	}
	return Result{Failed: true, Text: "Error: unknown tool " + name}
}
