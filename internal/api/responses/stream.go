// Package responses sends encoded OpenAI Responses requests and decodes their HTTP and SSE replies.
package responses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"velvet/internal/api"
)

// Stream sends an encoded request and delivers deltas from provider
// SSE events. It extracts completed tool calls and replayable reasoning.
func (ad Adapter) Stream(ctx context.Context, body json.RawMessage, delta func(api.Delta)) (api.Reply, error) {
	var a api.Reply
	req, err := http.NewRequestWithContext(ctx, "POST", ad.URL+"/responses", bytes.NewReader(body))
	if err != nil {
		return a, err
	}
	req.Header.Set("Content-Type", "application/json")
	if ad.Key != "" {
		req.Header.Set("Authorization", "Bearer "+ad.Key)
	}
	resp, err := ad.Client.Do(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return a, api.HTTPError(resp)
	}
	// Keep completed items by output index for compatible servers that omit
	// the final output array from the completion event.
	doneItems := make(map[int]json.RawMessage)
	outputStarted := false
	for eventData, err := range api.SSE(resp.Body) {
		if err != nil {
			return a, err
		}
		if bytes.Equal(eventData, []byte("[DONE]")) {
			break
		}
		var event struct {
			Type, Delta string
			api.OpenAIIssue
			SummaryIndex int `json:"summary_index"`
			OutputIndex  int `json:"output_index"`
			Item         json.RawMessage
			Response     struct {
				Model  string
				Output []json.RawMessage
				Usage  struct {
					Input int `json:"input_tokens"`
				}
				IncompleteDetails struct{ Reason string } `json:"incomplete_details"`
				Error             api.OpenAIIssue
			}
		}
		if err = json.Unmarshal(eventData, &event); err != nil {
			return a, err
		}
		// Some servers report web search activity before the output item event.
		outputStarted = outputStarted || strings.HasPrefix(event.Type, "response.web_search_call.")
		switch event.Type {
		case "response.output_item.added":
			outputStarted = true
		case "response.output_text.delta", "response.refusal.delta":
			outputStarted = outputStarted || event.Delta != ""
			delta(api.Delta{Text: event.Delta})
		case "response.reasoning_summary_text.delta":
			outputStarted = outputStarted || event.Delta != ""
			delta(api.Delta{Summary: event.Delta})
		case "response.reasoning_summary_part.added":
			// Separate subsequent summary parts in the display block.
			if event.SummaryIndex > 0 {
				outputStarted = true
				delta(api.Delta{Summary: "\n"})
			}
		case "response.output_item.done":
			outputStarted = true
			doneItems[event.OutputIndex] = event.Item
			var item struct{ Type string }
			if json.Unmarshal(event.Item, &item) == nil && item.Type == "reasoning" {
				delta(api.Delta{SummaryDone: true})
			}
		case "response.failed", "response.incomplete", "error":
			detail := strings.TrimSpace(event.Message + " " + event.Response.Error.Message)
			if event.Type == "response.incomplete" {
				reason := event.Response.IncompleteDetails.Reason
				if reason == "max_output_tokens" {
					return a, fmt.Errorf("%s: %w", event.Type, api.ErrMaxOutputTokens)
				}
				detail = strings.TrimSpace(reason + " " + detail)
			}
			if !outputStarted && (event.OpenAIIssue.ContextOverflow() || event.Response.Error.ContextOverflow()) {
				return a, fmt.Errorf("%w: %s: %s", api.ErrContextOverflow, event.Type, detail)
			}
			if detail == "" {
				return a, errors.New(event.Type)
			}
			return a, fmt.Errorf("%s: %s", event.Type, detail)
		case "response.completed":
			a.InputTokens = event.Response.Usage.Input
			a.Model = event.Response.Model
			if err := readOutput(&a, event.Response.Output); err != nil {
				return a, err
			}
			// A compatible server may repeat only search or reasoning metadata in
			// the final event. Recover completed items once, without duplicating calls.
			if a.Text == "" && len(a.Calls) == 0 && len(doneItems) > 0 {
				var output []json.RawMessage
				for _, index := range slices.Sorted(maps.Keys(doneItems)) {
					output = append(output, doneItems[index])
				}
				var completed api.Reply
				if err := readOutput(&completed, output); err != nil {
					return a, err
				}
				a.Text, a.Calls = completed.Text, completed.Calls
				if len(a.Reasoning) == 0 {
					a.Reasoning = completed.Reasoning
				}
			}
			if a.Text == "" && len(a.Calls) == 0 {
				return a, errors.New("empty completed response")
			}
			return a, nil
		}
	}
	return a, errors.New("stream ended before completion")
}

// readOutput normalizes completed items and prepares reasoning for stateless replay.
func readOutput(a *api.Reply, output []json.RawMessage) error {
	for _, item := range output {
		var m struct {
			Type, Name, Arguments string
			ID                    string `json:"call_id"`
			Content               []struct{ Text, Refusal string }
		}
		if err := json.Unmarshal(item, &m); err != nil {
			return err
		}
		switch m.Type {
		case "message":
			for _, c := range m.Content {
				a.Text += c.Text + c.Refusal
			}
		case "function_call":
			a.Calls = append(a.Calls, api.ToolCall{ID: m.ID, Name: m.Name, Arguments: m.Arguments})
		case "reasoning":
			// Another server may try to look up this provider-local ID and return
			// 404. Keep all other fields, including encrypted content, for replay.
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(item, &fields); err != nil {
				return err
			}
			if _, ok := fields["id"]; ok {
				delete(fields, "id")
				cleaned, err := json.Marshal(fields)
				if err != nil {
					return err
				}
				item = cleaned
			}
			a.Reasoning = append(a.Reasoning, item)
		}
	}
	return nil
}
