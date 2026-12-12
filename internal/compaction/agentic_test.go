package compaction

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"velvet/internal/api"
	"velvet/internal/api/responses"
)

// TestAgenticRedactsHistoricalReasoning checks that neither form of provider
// reasoning enters the summarizer transcript, even with ample input budget.
func TestAgenticRedactsHistoricalReasoning(t *testing.T) {
	for _, test := range []struct {
		name, item string
	}{
		{"text summary", `{"type":"reasoning","id":"private-id","summary":[{"type":"summary_text","text":"private-thought"}]}`},
		{"encrypted reasoning", `{"type":"reasoning","id":"private-id","encrypted_content":"opaque-reasoning","summary":[]}`},
	} {
		// Check the generated request for each native reasoning representation.
		t.Run(test.name, func(t *testing.T) {
			const want = "[Bot thinking]: [redacted]\n\n[Bot]: Visible answer."
			calls := 0
			// Capture the exact transcript handed to the summarizer.
			strategy := Agentic{Generate: func(_ context.Context, _, user string) (string, error) {
				calls++
				_, transcript, found := strings.Cut(user, "\n\nConversation:\n")
				if !found || transcript != want {
					t.Fatalf("summarizer transcript = %q, want %q", transcript, want)
				}
				return "Handoff.", nil
			}}
			m := message("assistant", "Visible answer.")
			m.Reasoning = []json.RawMessage{json.RawMessage(test.item)}
			prefix := []api.Message{m}
			if _, err := strategy.Compact(context.Background(), nil, prefix, 8000); err != nil || calls != 1 {
				t.Fatalf("expected one summary request, got %d and %v", calls, err)
			}
		})
	}
}

// TestSummaryToolImage uses two data URLs to check that image bytes have a
// flat token cost and never enter the textual summarizer input.
func TestSummaryToolImage(t *testing.T) {
	// toolImage builds one tool result with image data separate from the text.
	toolImage := func(data string) api.Message {
		return api.Message{Role: "user", Results: []api.ToolResult{{
			CallID:  "image-call",
			Content: api.Content{Text: "Read the image.", Images: []api.Image{{MIME: "image/png", Base64: data}}},
		}}}
	}
	ad := responses.Adapter{}
	small, large := toolImage("aW1hZ2U="), toolImage(strings.Repeat("aW1hZ2U=", 2000))
	// The wire item previously cost 1600 for the image plus the two text fragments.
	item := `{"call_id":"image-call","output":[{"text":"Read the image.","type":"input_text"},{"image_url":"data:image/png;base64,aW1hZ2U=","type":"input_image"}],"type":"function_call_output"}`
	head, tail, _ := strings.Cut(item, `"image_url":"data:image/png;base64,aW1hZ2U="`)
	want := 1600 + (len(head)+2)/3 + (len(tail)+2)/3
	if a, b := ad.EstimateMessage(small), ad.EstimateMessage(large); a != want || b != want {
		t.Fatalf("image estimate = %d and %d, want %d for both", a, b, want)
	}
	// Inspect the generated request rather than just the image serializer.
	strategy := Agentic{Generate: func(_ context.Context, _, user string) (string, error) {
		const want = "[Tool result]: Read the image.\n[image:image/png]"
		if !strings.HasSuffix(user, want) || strings.Contains(user, "aW1hZ2U=") || strings.Contains(user, "data:image/png") {
			t.Fatal("summary request did not preserve text and replace image bytes with a placeholder")
		}
		return "Handoff.", nil
	}}
	if _, err := strategy.Compact(context.Background(), nil, []api.Message{large}, 8000); err != nil {
		t.Fatal(err)
	}
}
