package compaction

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"velvet/internal/api"
	"velvet/internal/api/responses"
)

// message constructs one text message for the budget and cut tests.
func message(role, content string) api.Message {
	return api.Message{Role: role, Content: api.Content{Text: content}}
}

// Exercise repeated folds, failure and manual edits against the same checkpoint.
func TestCheckpoint(t *testing.T) {
	var w Window
	calls := 0
	fail := false
	// Validate the summary prompt and allow the test to force a failed summarizer call.
	strategy := Agentic{Generate: func(_ context.Context, system, user string) (string, error) {
		calls++
		if system != systemPrompt || !strings.Contains(user, "## Next") {
			t.Fatal("missing summary instructions")
		}
		if fail {
			return "", errors.New("offline")
		}
		return "handoff", nil
	}}
	ctx := context.Background()
	old := message("user", strings.Repeat("x", 2400))
	latest := message("user", "continue")
	source := []api.Message{old, latest}
	// project prepares the current fixture with a fixed budget so the test can compare repeated folds.
	project := func() ([]api.Message, error) {
		return w.Prepare(ctx, strategy, source, (responses.Adapter{}).EstimateMessage, 1000, 125, false)
	}
	got, err := project()
	if err != nil || len(got) != 2 || !strings.Contains(got[0].Text, "Context summary:") || !reflect.DeepEqual(got[1], latest) || !reflect.DeepEqual(source[0], old) {
		t.Fatalf("unexpected projection: %v", err)
	}
	before := calls
	if _, err = project(); err != nil || calls != before {
		t.Fatal("checkpoint not reused", err)
	}
	source = []api.Message{old, latest, message("assistant", strings.Repeat("z", 2400)), latest}
	fail = true
	covered := w.covered
	if _, err = project(); err == nil || w.covered != covered {
		t.Fatal("failed fold changed checkpoint")
	}
	fail = false
	if _, err = project(); err != nil || w.covered <= covered {
		t.Fatal("second fold failed", err)
	}
	// The stored boundary still applies if an editor changes covered text.
	source[0] = message("user", "edited")
	got, err = project()
	if err != nil || !strings.Contains(got[0].Text, "Context summary:") {
		t.Fatal("editing a covered message changed the stored boundary", err)
	}
	// A boundary outside the history is an explicit error rather than a fallback.
	source = []api.Message{latest}
	if _, err = project(); err == nil {
		t.Fatal("invalid boundary unexpectedly produced a request")
	}
}

// TestCompactionKeepsLatestUser checks that a tight budget cannot fold the active user turn.
func TestCompactionKeepsLatestUser(t *testing.T) {
	var w Window
	// Fail the test if the active turn reaches the summarizer.
	strategy := Agentic{Generate: func(_ context.Context, _, _ string) (string, error) {
		t.Fatal("the active user turn was sent for compaction")
		return "", nil
	}}
	source := []api.Message{
		message("user", "Previous task"),
		message("assistant", "Done"),
		message("user", strings.Repeat("x", 3300)),
		message("assistant", "Working"),
	}
	_, err := w.Prepare(context.Background(), strategy, source, (responses.Adapter{}).EstimateMessage, 1000, 125, false)
	if err == nil || !strings.Contains(err.Error(), "cannot compact the active turn") || w.covered != 0 {
		t.Fatalf("expected the oversized active turn to remain intact, got checkpoint %d and error %v", w.covered, err)
	}
}

// TestCompactionTriggerIncludesRequestOverhead makes one token of request
// overhead decide whether the estimated request reaches the automatic trigger.
func TestCompactionTriggerIncludesRequestOverhead(t *testing.T) {
	const limit = 1000
	source := []api.Message{message("user", strings.Repeat("earlier ", 80)), message("user", "Continue.")}
	atTrigger := limit*9/10 - EstimateMessages(source, (responses.Adapter{}).EstimateMessage)
	for _, overhead := range []int{atTrigger - 1, atTrigger} {
		var w Window
		calls := 0
		// Return a small summary so the assertion isolates the trigger decision.
		strategy := Agentic{Generate: func(_ context.Context, _, _ string) (string, error) {
			calls++
			return "Handoff.", nil
		}}
		got, err := w.Prepare(context.Background(), strategy, source, (responses.Adapter{}).EstimateMessage, limit, overhead, false)
		if err != nil {
			t.Fatal(err)
		}
		if overhead < atTrigger && (calls != 0 || w.Checkpoint().Covered != 0 || !reflect.DeepEqual(got[0], source[0])) {
			t.Fatal("request below the full-request trigger was compacted")
		}
		if overhead == atTrigger && (calls != 1 || w.Checkpoint().Covered != 1 || !strings.Contains(got[0].Text, "Context summary:")) {
			t.Fatal("request at the full-request trigger was not compacted")
		}
	}
}

// TestCompactionPreservesParallelToolPairs cuts a long first turn between two
// complete batches and keeps both calls and both results in the recent batch.
func TestCompactionPreservesParallelToolPairs(t *testing.T) {
	// calls and results build the two sides of one parallel batch.
	calls := func(first, second string) api.Message {
		return api.Message{Role: "assistant", Calls: []api.ToolCall{
			{ID: first, Name: "read_files", Arguments: "{}"},
			{ID: second, Name: "read_files", Arguments: "{}"},
		}}
	}
	results := func(first, second, a, b string) api.Message {
		return api.Message{Role: "user", Results: []api.ToolResult{
			{CallID: first, Content: api.Content{Text: a}},
			{CallID: second, Content: api.Content{Text: b}},
		}}
	}
	source := []api.Message{
		message("user", "Read both batches."),
		calls("old-a", "old-b"),
		results("old-a", "old-b", strings.Repeat("large-old-output ", 400), "old-second-result"),
		calls("recent-a", "recent-b"),
		results("recent-a", "recent-b", "recent-first-result", "recent-second-result"),
	}
	// Check that the two old results reach the summarizer and the recent results stay out.
	strategy := Agentic{Generate: func(_ context.Context, _, user string) (string, error) {
		if !strings.Contains(user, "large-old-output") || !strings.Contains(user, "old-second-result") ||
			strings.Contains(user, "recent-first-result") || strings.Contains(user, "recent-second-result") {
			t.Fatalf("wrong batch in summary input: %q", user)
		}
		return "Handoff.", nil
	}}
	var w Window
	got, err := w.Prepare(context.Background(), strategy, source, (responses.Adapter{}).EstimateMessage, 1600, 150, false)
	if err != nil || w.Checkpoint().Covered != 3 || len(got) != 3 {
		t.Fatalf("expected a cut after the first batch, got %d covered messages and %v", w.Checkpoint().Covered, err)
	}
	for i, p := range got[1:] {
		if !reflect.DeepEqual(p, source[3+i]) {
			t.Fatal("recent batch changed across the cut")
		}
	}
}

// TestCompactionDiscardsLateHandoff protects the checkpoint when cancellation
// arrives just before a successful summarizer returns.
func TestCompactionDiscardsLateHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Simulate a completed summary that loses the race with user cancellation.
	strategy := Agentic{Generate: func(_ context.Context, _, _ string) (string, error) {
		cancel()
		return "Late handoff.", nil
	}}
	source := []api.Message{message("user", strings.Repeat("old ", 600)), message("user", "Continue.")}
	var w Window
	if _, err := w.Prepare(ctx, strategy, source, (responses.Adapter{}).EstimateMessage, 1000, 125, false); !errors.Is(err, context.Canceled) || w.Checkpoint().Covered != 0 {
		t.Fatalf("cancelled compaction changed the checkpoint or returned %v", err)
	}
}
