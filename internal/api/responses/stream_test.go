package responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"velvet/internal/api"
)

// TestStreamJoinsEventData checks that one JSON event may contain several data lines.
func TestStreamJoinsEventData(t *testing.T) {
	// A comment inside the event does not separate its data lines from each other.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: response.output_text.delta
data: {"type":"response.output_text.delta",
: keepalive
data: "delta":"Hello"}

data: {"type":"response.completed","response":{"output":[{"type":"message","content":[{"text":"Hello"}]}]}}

`)
	}))
	defer srv.Close()

	var deltas []string
	// Capture the incremental text to check that the event is dispatched once.
	a, err := (Adapter{Client: srv.Client(), URL: srv.URL}).Stream(t.Context(), json.RawMessage("{}"), func(d api.Delta) {
		deltas = append(deltas, d.Text)
	})
	if err != nil || a.Text != "Hello" || len(deltas) != 1 || deltas[0] != "Hello" {
		t.Fatalf("unexpected response: text=%q deltas=%q error=%v", a.Text, deltas, err)
	}
}

// TestSearchStreamCompletesWithoutFinalOutput checks that a server-side search can return its final items before response.completed.
func TestSearchStreamCompletesWithoutFinalOutput(t *testing.T) {
	// Return the completed items separately from the completion event.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `data: {"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"type":"output_text","text":"Found it."}]}}

data: {"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed"}}

data: {"type":"response.output_item.done","output_index":2,"item":{"type":"reasoning","id":"server-only","encrypted_content":"retained","summary":[{"type":"summary_text","text":"brief"}],"status":"completed"}}

data: {"type":"response.completed","response":{"output":[]}}

`)
	}))
	defer srv.Close()
	// Ignore text deltas so the assertions can focus on the reconstructed output items.
	a, err := (Adapter{Client: srv.Client(), URL: srv.URL}).Stream(t.Context(), json.RawMessage("{}"), func(api.Delta) {})
	if err != nil || a.Text != "Found it." || len(a.Reasoning) != 1 {
		t.Fatalf("unexpected search result: %+v, %v", a, err)
	}
	// Only the provider-local ID should disappear before the item enters history.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(a.Reasoning[0], &fields); err != nil {
		t.Fatal(err)
	}
	if fields["id"] != nil || string(fields["type"]) != `"reasoning"` || string(fields["status"]) != `"completed"` ||
		string(fields["encrypted_content"]) != `"retained"` || string(fields["summary"]) != `[{"type":"summary_text","text":"brief"}]` {
		t.Fatalf("unexpected reasoning fields: %s", a.Reasoning[0])
	}
}

// TestCancelActiveStream checks that cancellation interrupts a live streaming HTTP request.
func TestCancelActiveStream(t *testing.T) {
	// Keep the provider connection open until the caller cancels it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Cancel on the first delta to exercise a request that is already streaming.
	_, err := (Adapter{Client: srv.Client(), URL: srv.URL}).Stream(ctx, json.RawMessage("{}"), func(api.Delta) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("stream cancellation: %v", err)
	}
}

// TestMetadataOnlyCompletion recovers a finished message but never treats a delta alone as complete.
func TestMetadataOnlyCompletion(t *testing.T) {
	for _, done := range []bool{false, true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "data: "+`{"type":"response.output_text.delta","delta":"Hello"}`+"\n\n")
			if done {
				fmt.Fprint(w, "data: "+`{"type":"response.output_item.done","output_index":1,"item":{"type":"message","content":[{"text":"Hello"}]}}`+"\n\n")
			}
			fmt.Fprint(w, "data: "+`{"type":"response.completed","response":{"output":[{"type":"web_search_call"}]}}`+"\n\n")
		}))
		reply, err := (Adapter{Client: srv.Client(), URL: srv.URL}).Stream(t.Context(), nil, func(api.Delta) {})
		srv.Close()
		if done && (err != nil || reply.Text != "Hello") || !done && err == nil {
			t.Fatalf("done=%v reply=%+v error=%v", done, reply, err)
		}
	}
}
