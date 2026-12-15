package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"time"

	"velvet/internal/api"
	"velvet/internal/api/chatcompletions"
	"velvet/internal/api/responses"
	"velvet/internal/compaction"
	"velvet/internal/prompt"
	"velvet/internal/tools"
)

// stopRedirect leaves redirects to the caller so credentials are sent only to the configured endpoint.
func stopRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Non-streaming exchanges use the shared timeout in addition to any caller deadline.
var httpClient = &http.Client{Timeout: 10 * time.Minute, CheckRedirect: stopRedirect}

// Streaming requests run until completion or cancellation by the caller.
var streamClient = &http.Client{CheckRedirect: stopRedirect}

// modelAdapter binds the active protocol to the selected connection.
func modelAdapter(protocol, url, key string) api.Adapter {
	if protocol == "chat-completions" {
		return chatcompletions.Adapter{Client: streamClient, URL: url, Key: key}
	}
	return responses.Adapter{Client: streamClient, URL: url, Key: key}
}

// contextEstimate is the estimated input size and its model limit.
type contextEstimate struct {
	tokens, limit int
}

// streamDelta carries the prepared input estimate or a piece of the streamed response.
type streamDelta struct {
	estimate contextEstimate
	api.Delta
}

// chatInstructions builds the system prompt for a turn or an offline export.
// A present archive override supplies the complete prompt, even when empty.
func chatInstructions(workingDir string, override *string, conversationRules string) (string, error) {
	if override != nil {
		return *override, nil
	}
	homeDir, _ := os.UserHomeDir()
	rules, err := prompt.LoadRules(homeDir, workingDir, conversationRules)
	if err != nil {
		return "", fmt.Errorf("load AGENTS.md rules: %w", err)
	}
	return prompt.Build(workingDir, runtime.GOOS, time.Now(), rules), nil
}

// chatRequest supplies the common chat options. An empty effort uses the provider default.
func chatRequest(model, instructions, effort string) api.Request {
	defs := make([]api.Tool, 0, len(tools.Available))
	for _, tool := range tools.Available {
		defs = append(defs, api.Tool{Name: tool.Name, Description: tool.Description, Parameters: tool.Parameters, Strict: tool.Strict})
	}
	return api.Request{Model: model, Instructions: instructions, ReasoningEffort: effort,
		Messages: []api.Message{}, Tools: defs, WebSearch: true, CaptureReasoning: true}
}

// requestOverhead estimates the encoded request with its input still empty.
func requestOverhead(adapter api.Adapter, request api.Request) (int, error) {
	body, err := adapter.Encode(request)
	if err != nil {
		return 0, err
	}
	return api.EstimateJSON(body), nil
}

// assembleChatRequest projects the history using compaction and encodes the exact body sent to the model.
func assembleChatRequest(ctx context.Context, adapter api.Adapter, request api.Request, input []api.Message, window *compaction.Window, strategy compaction.Strategy, limit int, force bool) (json.RawMessage, int, error) {
	overhead, err := requestOverhead(adapter, request)
	if err != nil {
		return nil, 0, err
	}
	request.Messages, err = window.Prepare(ctx, strategy, input, adapter.EstimateMessage, limit, overhead, force)
	if err != nil {
		return nil, 0, err
	}
	body, err := adapter.Encode(request)
	return body, overhead + compaction.EstimateMessages(request.Messages, adapter.EstimateMessage), err
}

// streamRequest encodes a request that does not require a context projection.
func streamRequest(ctx context.Context, adapter api.Adapter, request api.Request, delta func(api.Delta)) (api.Reply, error) {
	body, err := adapter.Encode(request)
	if err != nil {
		return api.Reply{}, err
	}
	return adapter.Stream(ctx, body, delta)
}

// streamTurn prepares the context under ctx and generates the reply under
// stream. A steer cancels only stream, including a retry after input overflow.
func streamTurn(ctx, stream context.Context, url, key, model, workingDir string, input []api.Message, delta func(streamDelta), state *requestContext) (api.Reply, error) {
	var override *string
	var effort, protocol, conversationRules string
	var instructions *string
	if state != nil {
		protocol = state.profile.Type
		override = state.systemPromptOverride
		conversationRules = state.conversationRules
		effort = state.profile.ReasoningEffort[model]
		instructions = state.instructions
	}
	// A tool continuation reuses the prompt that was sent before running tools.
	if instructions == nil {
		text, err := chatInstructions(workingDir, override, conversationRules)
		if err != nil {
			return api.Reply{}, err
		}
		instructions = &text
		if state != nil {
			state.instructions = instructions
		}
	}
	adapter := modelAdapter(protocol, url, key)
	request := chatRequest(model, *instructions, effort)
	// forward sends wire deltas through the application callback, which also carries estimates.
	forward := func(d api.Delta) { delta(streamDelta{Delta: d}) }
	if state == nil {
		request.Messages = input
		return streamRequest(stream, adapter, request, forward)
	}
	// Resolve the limit once for this model and connection. Keep the catalog
	// value available when the user clears a manual override.
	if state.limit == 0 {
		state.limit = modelInputLimit(ctx, connection{url, key, model}, state.profile)
		if state.profile.MaxInputTokens[model] == 0 {
			state.automaticLimit = state.limit
		}
	}
	strategy := state.strategy
	if strategy == nil {
		const maxSummaryOutputTokens = 8192
		// Use 10% of the input limit initially. The existing summary ceiling
		// leaves extra room when a reasoning model exhausts that initial budget.
		summaryOutputLimit := min(maxSummaryOutputTokens, max(1, state.limit/10))
		// Ignore partial deltas because only the completed handoff can be saved.
		discard := func(api.Delta) {}
		// Generate uses the active connection and returns completed summary text.
		strategy = compaction.Agentic{Generate: func(ctx context.Context, system, user string) (string, error) {
			summary := api.Request{Model: model, Instructions: system, Messages: []api.Message{{Role: "user", Content: api.Content{Text: user}}}}
			// The subscription endpoint uses its own output budget.
			if state.profile.Type != "chatgpt" {
				summary.MaxOutputTokens = summaryOutputLimit
			}
			result, err := streamRequest(ctx, adapter, summary, discard)
			// Retry this summary once with more output room. Keep that budget for
			// the remaining chunks so they do not repeat the exhausted request.
			if state.profile.Type != "chatgpt" && summaryOutputLimit < maxSummaryOutputTokens &&
				errors.Is(err, api.ErrMaxOutputTokens) && ctx.Err() == nil {
				summaryOutputLimit = maxSummaryOutputTokens
				summary.MaxOutputTokens = summaryOutputLimit
				result, err = streamRequest(ctx, adapter, summary, discard)
			}
			return result.Text, err
		}}
	}
	estimate := state.previousEstimate
	limit := state.limit
	// If actual usage exceeded the estimate, scale the budget into estimated
	// units. The quarter-limit floor prevents a single outlier from collapsing it.
	if state.previousUsage > estimate && estimate > 0 {
		limit = max(limit/4, int(float64(limit)*float64(estimate)/float64(state.previousUsage)))
	}
	var overflow error
	removed := 0
	for {
		if err := stream.Err(); err != nil {
			return api.Reply{}, err
		}
		recovering := overflow != nil
		// Work on a copy until the new summary has been durably saved.
		window := state.window
		before := window.Checkpoint()
		payload, estimate, err := assembleChatRequest(ctx, adapter, request, input, &window, strategy, limit, recovering)
		if err != nil {
			if recovering {
				return api.Reply{}, fmt.Errorf("%w; context overflow recovery failed: %w", overflow, err)
			}
			return api.Reply{}, err
		}
		after := window.Checkpoint()
		// Save a new summary before using it so reopening projects the same input.
		if state.saveCompaction != nil && after.Covered > before.Covered {
			// A retry still projects the original request input. Apply its
			// next cut relative to the journal left by the preceding save.
			after.Covered -= removed
			dropped, err := state.saveCompaction(after)
			if err != nil {
				return api.Reply{}, fmt.Errorf("save context summary: %w", err)
			}
			removed += dropped
		}
		state.window = window
		// An input accepted during compaction belongs in the first request
		// after the checkpoint. Discard the body prepared without that input.
		if err := stream.Err(); err != nil {
			return api.Reply{}, err
		}
		// The header uses the unscaled model limit for both attempts.
		delta(streamDelta{estimate: contextEstimate{estimate, state.limit}})
		result, err := adapter.Stream(stream, payload, forward)
		if err == nil {
			// Keep an estimate paired with the usage of the same completed request.
			state.previousEstimate = estimate
			state.previousUsage = result.InputTokens
		}
		// A second overflow, or any other failure, ends this request.
		if recovering || !errors.Is(err, api.ErrContextOverflow) {
			return result, err
		}
		overflow = err
	}
}

// requestContext lives only for the current chat and provider/model combination.
// It keeps a prompt snapshot across automatic tool continuations within a turn.
type requestContext struct {
	identity                               string
	systemPromptOverride                   *string
	conversationRules                      string
	instructions                           *string
	profile                                connectionConfig
	strategy                               compaction.Strategy
	window                                 compaction.Window
	saveCompaction                         func(compaction.Checkpoint) (int, error)
	automaticLimit                         int
	limit, previousUsage, previousEstimate int
}

// modelInputLimit resolves the usable input budget for a connection and model, with an override before catalog lookup.
func modelInputLimit(ctx context.Context, conn connection, profile connectionConfig) int {
	// The override is keyed by the requested model on the current connection.
	if limit := profile.MaxInputTokens[conn.model]; limit > 0 {
		return limit
	}
	catalog, err := fetchCatalog(ctx, conn, profile.CatalogClientVersion)
	if err == nil {
		for _, models := range [][]catalogModel{catalog.Models, catalog.Data} {
			for _, m := range models {
				// Subscription catalogs can identify models by slug.
				if m.ID != conn.model && m.Slug != conn.model {
					continue
				}
				window := m.ContextWindow
				if window <= 0 {
					window = m.ContextLength
				}
				// Honor the reported input limit, capped by the total context
				// window when both are available.
				if m.MaxInputTokens > 0 {
					if window > 0 {
						return min(window, m.MaxInputTokens)
					}
					return m.MaxInputTokens
				}
				if window > 0 {
					// Reserve the remaining 10% for output when only the total
					// context window is known.
					return max(1, window*9/10)
				}
			}
		}
	}
	// Use the local fallback when the catalog gives no usable input limit.
	return 128000
}
