package chatcompletions

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"velvet/internal/api"
)

// TestStreamCollectsToolCalls checks argument framing, index order and trailing usage.
func TestStreamCollectsToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `data: {"model":"fixture","choices":[{"index":0,"delta":{"reasoning_content":"Thinking"}}]}

data: {"choices":[{"index":0,"delta":{"content":"Working.","tool_calls":[{"index":1,"id":"b","function":{"name":"read_files","arguments":"{\"b\":"}},{"index":0,"id":"a","function":{"name":"read_files","arguments":"{\"a\":"}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":90}}

data: [DONE]

`)
	}))
	defer srv.Close()
	var deltas []api.Delta
	reply, err := (Adapter{Client: srv.Client(), URL: srv.URL + "/v1", Key: "fixture"}).Stream(t.Context(), json.RawMessage("{}"), func(d api.Delta) {
		deltas = append(deltas, d)
	})
	want := []api.ToolCall{
		{ID: "a", Name: "read_files", Arguments: `{"a":1}`},
		{ID: "b", Name: "read_files", Arguments: `{"b":2}`},
	}
	if err != nil || reply.Model != "fixture" || reply.Text != "Working." || reply.InputTokens != 90 || !slices.Equal(reply.Calls, want) {
		t.Fatalf("unexpected reply: %+v, %v", reply, err)
	}
	if !slices.Equal(deltas, []api.Delta{{Summary: "Thinking"}, {SummaryDone: true}, {Text: "Working."}}) {
		t.Fatalf("unexpected stream deltas: %+v", deltas)
	}
}

// TestStreamRejectsIncompleteCalls ensures a capped response cannot dispatch partial arguments.
func TestStreamRejectsIncompleteCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"read_files","arguments":"{"}}]},"finish_reason":"length"}]}

data: [DONE]

`)
	}))
	defer srv.Close()
	reply, err := (Adapter{Client: srv.Client(), URL: srv.URL}).Stream(t.Context(), json.RawMessage("{}"), func(api.Delta) {})
	if !errors.Is(err, api.ErrMaxOutputTokens) || len(reply.Calls) != 0 {
		t.Fatalf("capped stream returned calls: %+v, %v", reply.Calls, err)
	}
}
