// Package compaction builds a bounded model input from a portable conversation.
package compaction

import (
	"context"
	"errors"
	"fmt"
	"velvet/internal/api"
)

// Strategy replaces an older prefix with messages suitable for the next request.
type Strategy interface {
	Compact(ctx context.Context, previous, prefix []api.Message, inputLimit int) ([]api.Message, error)
}

// Window projects a canonical transcript into a summary and its recent tail.
type Window struct {
	covered     int
	replacement []api.Message
}

// Checkpoint is the summary and the number of stored journal messages it replaces.
type Checkpoint struct {
	Covered     int
	Replacement []api.Message
}

// Checkpoint returns the current projection for the archive.
func (w Window) Checkpoint() Checkpoint {
	return Checkpoint{w.covered, w.replacement}
}

// Restore uses the stored boundary as authored, including a leading summary
// whose original messages have already been removed.
func Restore(checkpoint Checkpoint) Window {
	return Window{covered: checkpoint.Covered, replacement: checkpoint.Replacement}
}

// EstimateMessages adds the cost of each message in the selected protocol's units.
func EstimateMessages(messages []api.Message, estimate func(api.Message) int) int {
	total := 0
	for _, message := range messages {
		total += estimate(message)
	}
	return total
}

// Estimate counts a validated window's summary and remaining input without compacting.
func (w Window) Estimate(input []api.Message, estimate func(api.Message) int) int {
	return EstimateMessages(w.replacement, estimate) + EstimateMessages(input[w.covered:], estimate)
}

// Prepare leaves source history intact and installs a checkpoint only after
// the replacement fits. Force bypasses the automatic trigger after a provider
// rejection and requires the new projection to be smaller. A zero limit skips
// the automatic check, and a nil strategy returns an error if a cut is required.
func (w *Window) Prepare(ctx context.Context, strategy Strategy, input []api.Message, estimate func(api.Message) int, limit, overhead int, force bool) ([]api.Message, error) {
	// A malformed boundary cannot be applied to this transcript.
	if w.covered < 0 || w.covered > len(input) {
		return nil, fmt.Errorf("compaction covers %d messages in a history of %d", w.covered, len(input))
	}
	tail := input[w.covered:]
	// joined returns a request projection while protecting the checkpoint slice from later appends.
	joined := func(prefix, tail []api.Message) []api.Message {
		// Keep the saved replacement independent of its transient tail.
		return append(prefix[:len(prefix):len(prefix)], tail...)
	}
	// An offline caller can project the saved summary and tail without a known budget.
	if limit == 0 && !force {
		return joined(w.replacement, tail), nil
	}
	costs := make([]int, len(tail))
	// A previous summary still consumes part of the next request.
	total := overhead + EstimateMessages(w.replacement, estimate)
	for i, msg := range tail {
		// Count the complete message before considering its boundary.
		costs[i] = estimate(msg)
		total += costs[i]
	}
	// A provider rejection makes the rejected estimate an upper bound for
	// the retry, even when the original request fell below the model limit.
	if force {
		limit = min(limit, total)
	}
	// Trigger below the input limit to leave room for estimation error.
	trigger := limit * 9 / 10
	if !force && total < trigger {
		return joined(w.replacement, tail), nil
	}
	// Subtract request overhead before reserving 70% for recent history.
	// The rest leaves room for the summary, and 20,000 caps the target on
	// large models. Whole items and tool groups can cross this target.
	budget := min(20000, (trigger-overhead)*7/10)
	// Group all assistant calls with their outputs, including parallel calls.
	safe := make([]bool, len(tail))
	latestUser := -1
	pending := make(map[string]bool)
	for i, msg := range tail {
		if msg.IsUserPrompt() {
			latestUser = i
		}
		// A result-only message cannot start the tail. Pending IDs also prevent
		// dividing a batch of parallel calls from any of its results.
		safe[i] = len(pending) == 0 && len(msg.Results) == 0
		for _, id := range msg.Calls {
			pending[id.ID] = true
		}
		for _, id := range msg.Results {
			delete(pending, id.CallID)
		}
	}
	// Walk backward toward the retention budget, remembering the last safe cut
	// that fits. An oversized item can end the scan before we reach the target.
	cut, retained := 0, 0
	for i := len(tail) - 1; i > 0; i-- {
		retained += costs[i]
		// Earlier cuts only add more items. Stop when the tail and overhead
		// alone would leave no room for a summary.
		if overhead+retained >= limit {
			break
		}
		// Preserve the latest user turn. When it starts at index zero, cutting
		// later can still summarize part of a long first-turn tool loop.
		if !safe[i] || (latestUser > 0 && i > latestUser) {
			continue
		}
		cut = i
		if retained >= budget {
			break
		}
	}
	// A request can reach the trigger even when no safe cut exists. Keep the
	// existing context if it fits, otherwise surface the limit to the user.
	if cut <= 0 && !force && total <= limit {
		return joined(w.replacement, tail), nil
	}
	if cut <= 0 {
		return nil, fmt.Errorf("cannot compact the active turn within the %d-token input limit", limit)
	}
	if strategy == nil {
		return nil, errors.New("context compaction is required before the next model request")
	}
	// Fold only the newly covered prefix into the previous summary.
	rep, err := strategy.Compact(ctx, w.replacement, tail[:cut], limit)
	if err != nil {
		return nil, fmt.Errorf("context compaction: %w", err)
	}
	// A strategy can return a handoff just as cancellation arrives. Keep the
	// existing checkpoint so a cancelled request cannot publish that handoff.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Publish the new boundary only after a nonempty summary fits with the
	// original retained items and request overhead.
	if len(rep) == 0 || overhead+EstimateMessages(rep, estimate)+EstimateMessages(tail[cut:], estimate) >= limit {
		return nil, fmt.Errorf("compacted context exceeds the %d-token input limit", limit)
	}
	w.covered += cut
	w.replacement = rep
	return joined(rep, tail[cut:]), nil
}
