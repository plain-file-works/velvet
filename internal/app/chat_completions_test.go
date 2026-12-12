package app

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestChatCompletionsExportMatchesRequest checks config selection, offline export and
// live sending with the same ACF, including a tool result from a previous turn.
func TestChatCompletionsExportMatchesRequest(t *testing.T) {
	s := responsesWireFixture(t)
	sent := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected request route %s", r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		sent <- body
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Done.\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	profile := connectionConfig{Name: "Local", Type: "chat-completions", BaseURL: srv.URL + "/v1", Model: "fixture",
		MaxInputTokens: map[string]int{"fixture": 128000}, ReasoningEffort: map[string]string{"fixture": "low"}}
	cfg := config{Active: profile.Name, Connections: []connectionConfig{profile}}
	if err := cfg.validate(); err != nil {
		t.Fatal(err)
	}
	var exported bytes.Buffer
	if err := writeContext(&exported, s.path, t.TempDir(), cfg); err != nil {
		t.Fatal(err)
	}
	input, err := s.inputFor()
	if err != nil {
		t.Fatal(err)
	}
	state := requestContext{profile: profile, limit: 128000}
	reply, err := respond(t.Context(), profile.BaseURL, "", profile.Model, s.workingDir(), input, func(streamDelta) {}, &state)
	if err != nil || reply.Text != "Done." {
		t.Fatalf("unexpected completion: %+v, %v", reply, err)
	}
	if !bytes.Equal(exported.Bytes(), <-sent) {
		t.Fatal("offline export differs from Chat Completions HTTP body")
	}
	for _, field := range []string{`"messages":`, `"tool_call_id":"fixture-call"`, `"reasoning_effort":"low"`} {
		if !strings.Contains(exported.String(), field) {
			t.Fatalf("export omitted %s", field)
		}
	}
	if strings.Contains(exported.String(), "reasoning.encrypted_content") || strings.Contains(exported.String(), "fixture-thinking") {
		t.Fatal("export included Responses-specific reasoning")
	}
}
