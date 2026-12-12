package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// OpenAIIssue is shared by HTTP and streaming error envelopes. Compatible
// servers can return a numeric code, so keep its JSON spelling.
type OpenAIIssue struct {
	Code    json.RawMessage
	Message string
}

// ContextOverflow recognizes explicit input-window errors. Match common messages
// for compatible providers that omit the structured code.
func (issue OpenAIIssue) ContextOverflow() bool {
	switch string(issue.Code) {
	case `"context_length_exceeded"`, `"context_window_exceeded"`:
		return true
	}
	message := strings.ToLower(issue.Message)
	return strings.Contains(message, "maximum context length") ||
		strings.Contains(message, "context window exceeded") ||
		strings.Contains(message, "exceeds the context window") ||
		strings.Contains(message, "prompt is too long")
}

// HTTPError preserves the HTTP status and message. Only request-size rejections
// are eligible for overflow recovery.
func HTTPError(r *http.Response) error {
	var v struct{ Error OpenAIIssue }
	_ = json.NewDecoder(r.Body).Decode(&v)
	switch r.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		if v.Error.ContextOverflow() {
			return fmt.Errorf("%w: OpenAI HTTP %d: %s", ErrContextOverflow, r.StatusCode, v.Error.Message)
		}
	}
	return fmt.Errorf("OpenAI HTTP %d: %s", r.StatusCode, v.Error.Message)
}
