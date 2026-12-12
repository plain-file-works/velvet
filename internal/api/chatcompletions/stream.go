package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"velvet/internal/api"
)

// chunk carries incremental fields for a single choice plus optional final usage.
type chunk struct {
	Model string
	Error *api.OpenAIIssue
	Usage struct {
		PromptTokens int `json:"prompt_tokens"`
	}
	Choices []struct {
		Index        int
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content, Refusal, Reasoning string
			ReasoningContent            string `json:"reasoning_content"`
			ToolCalls                   []struct {
				Index    int
				ID       string
				Function callFunction
			} `json:"tool_calls"`
		}
	}
}

// Stream reads text and reasoning deltas and assembles complete calls before returning them.
func (ad Adapter) Stream(ctx context.Context, body json.RawMessage, emit func(api.Delta)) (api.Reply, error) {
	var reply api.Reply
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ad.URL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return reply, err
	}
	req.Header.Set("Content-Type", "application/json")
	if ad.Key != "" {
		req.Header.Set("Authorization", "Bearer "+ad.Key)
	}
	resp, err := ad.Client.Do(req)
	if err != nil {
		return reply, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, api.HTTPError(resp)
	}

	calls := make(map[int]api.ToolCall)
	var finish string
	var thinking, started bool
	for data, err := range api.SSE(resp.Body) {
		if err != nil {
			return reply, err
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			break
		}
		var event chunk
		if err := json.Unmarshal(data, &event); err != nil {
			return reply, err
		}
		if event.Error != nil {
			if !started && event.Error.ContextOverflow() {
				return reply, fmt.Errorf("%w: %s", api.ErrContextOverflow, event.Error.Message)
			}
			return reply, fmt.Errorf("Chat Completions error: %s", event.Error.Message)
		}
		if event.Model != "" {
			reply.Model = event.Model
		}
		// Some providers send usage in a final chunk with no choices.
		if event.Usage.PromptTokens > 0 {
			reply.InputTokens = event.Usage.PromptTokens
		}
		for _, choice := range event.Choices {
			// Velvet asks for one completion, so only the first choice can drive tools.
			if choice.Index != 0 {
				continue
			}
			d := choice.Delta
			reasoning := d.ReasoningContent
			if reasoning == "" {
				reasoning = d.Reasoning
			}
			if reasoning != "" {
				thinking, started = true, true
				emit(api.Delta{Summary: reasoning})
			}
			text := d.Content + d.Refusal
			if thinking && (text != "" || len(d.ToolCalls) > 0 || choice.FinishReason != "") {
				emit(api.Delta{SummaryDone: true})
				thinking = false
			}
			if text != "" {
				started = true
				reply.Text += text
				emit(api.Delta{Text: text})
			}
			for _, part := range d.ToolCalls {
				started = true
				call := calls[part.Index]
				if part.ID != "" {
					call.ID = part.ID
				}
				if part.Function.Name != "" {
					call.Name = part.Function.Name
				}
				call.Arguments += part.Function.Arguments
				calls[part.Index] = call
			}
			if choice.FinishReason != "" {
				finish = choice.FinishReason
			}
		}
	}

	// An incomplete stream or a capped answer must never dispatch partial arguments.
	switch finish {
	case "":
		return reply, errors.New("stream ended before completion")
	case "length":
		return reply, api.ErrMaxOutputTokens
	case "stop", "tool_calls":
		for _, index := range slices.Sorted(maps.Keys(calls)) {
			reply.Calls = append(reply.Calls, calls[index])
		}
		if reply.Text == "" && len(reply.Calls) == 0 {
			return reply, errors.New("empty completed response")
		}
		return reply, nil
	default:
		return reply, fmt.Errorf("Chat Completions stopped: %s", finish)
	}
}
