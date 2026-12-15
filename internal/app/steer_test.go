package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"velvet/internal/acf"
	"velvet/internal/api"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// Behavioral reference for the streaming, tool and compaction scenarios:
// https://github.com/openai/codex/blob/rust-v0.177.3/codex-rs/core/tests/suite/pending_input.rs

// steerChat uses a real archive and a known input limit so the fixture
// receives only requests for the conversation, never catalog lookups.
func steerChat(t *testing.T, endpoint string) *ui {
	t.Helper()
	s, err := openSession(filepath.Join(t.TempDir(), "chat.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	m := &ui{s: s, model: "test", endpoint: endpoint, approvals: approveAll, width: 90, height: 18}
	m.contextState = requestContext{identity: m.contextIdentity(), limit: 128000}
	// Release a blocked HTTP request even if an assertion fails mid-stream.
	t.Cleanup(func() {
		if m.cancel != nil {
			m.cancel()
		}
		m.s.file.Close()
	})
	return m
}

// steer submits through the real composer. The outstanding command must
// remain the only reader of worker events until its step completes.
func steer(t *testing.T, m *ui, text string) {
	t.Helper()
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text)})
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil || !m.busy || len(m.draft) != 0 || m.pos != 0 {
		t.Fatal("steer started concurrent work or did not clear the submitted draft")
	}
}

// TestSteerDuringStream follows Codex's injected_user_input_triggers_follow_up_request_with_deltas.
// The first stream never completes on its own. The replacement must omit
// partial output even though that output remains visible after reopening.
func TestSteerDuringStream(t *testing.T) {
	for _, protocol := range []string{"responses", "chat-completions"} {
		// Exercise the same Enter path with each adapter's actual HTTP framing.
		t.Run(protocol, func(t *testing.T) {
			var requests atomic.Int32
			// Inspect the exact input received by the server before emitting any output.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Input, Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				var got []string
				for _, item := range append(body.Input, body.Messages...) {
					if item.Role != "system" {
						got = append(got, item.Role+":"+item.Content)
					}
				}
				first := requests.Add(1) == 1
				want := []string{"user:first prompt"}
				if !first {
					want = append(want, "user:second prompt")
				}
				if !slices.Equal(got, want) {
					t.Errorf("unexpected conversation: %q", got)
				}
				if first {
					if protocol == "responses" {
						writeCompactionEvent(w, obj{"type": "response.output_text.delta", "delta": "partial"})
					} else {
						fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"partial"}}]}`+"\n\n")
					}
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
					case <-time.After(5 * time.Second):
						t.Error("steer did not cancel the first stream")
					}
					return
				}
				if protocol == "responses" {
					completeCompactionResponse(w, "done", 42)
				} else {
					fmt.Fprint(w, "data: "+`{"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				}
			}))
			t.Cleanup(server.Close)
			m := steerChat(t, server.URL)
			m.contextState.profile.Type = protocol
			m.draft = []rune("first prompt")
			cmd := m.send(false)
			for m.partial == "" && cmd != nil {
				_, cmd = m.Update(cmd())
			}
			if m.partial != "partial" || !strings.Contains(ansi.Strip(m.View()), "Enter steer") {
				t.Fatal("missing streamed text or steer shortcut", m.status)
			}
			// An empty submission does not interrupt the model or send another request.
			m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			steer(t, m, "second prompt")
			m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("unsent")})
			driveChat(t, m, cmd)
			if requests.Load() != 2 || m.busy || m.status != "" || string(m.draft) != "unsent" {
				t.Fatal("incorrect continuation", requests.Load(), m.status, string(m.draft))
			}
			if err := m.s.file.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := openSession(m.s.path)
			if err != nil {
				t.Fatal(err)
			}
			m.s = reopened
			if len(reopened.turns) != 3 || reopened.turns[1].Content != "second prompt" || reopened.turns[2].Content != "done" ||
				len(reopened.lines) != 4 || reopened.lines[1].Role != "interrupted" || reopened.lines[1].Text != "partial" {
				t.Fatalf("unexpected replay: %+v", reopened.lines)
			}
		})
	}
}

// TestSteerDuringTools adapts Codex's steers_during_tool_drain_preserve_tool_output_and_each_input.
// Hold a real fetch open across two submissions and check the next request
// for a single ordered batch followed by both user messages.
func TestSteerDuringTools(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	// Serve both the tool's page and the model's continuation.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			close(started)
			select {
			case <-release:
				fmt.Fprint(w, "held tool result")
			case <-r.Context().Done():
				t.Error("running tool was cancelled")
			}
			return
		}
		requests.Add(1)
		var body struct {
			Input []struct {
				Type, Role, Content, Output string
				ID                          string `json:"call_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		items := body.Input
		if len(items) != 7 || items[0].Content != "first" ||
			items[1].Type != "function_call" || items[2].Type != "function_call" ||
			items[3].Type != "function_call_output" || items[3].ID != "a" || !strings.Contains(items[3].Output, "held tool result") ||
			items[4].ID != "b" || !strings.Contains(items[4].Output, "canceled") ||
			items[5].Role != "user" || items[5].Content != "second" || items[6].Role != "user" || items[6].Content != "third" {
			t.Errorf("unexpected input: %+v", items)
		}
		completeCompactionResponse(w, "done", 0)
	}))
	t.Cleanup(server.Close)
	m := steerChat(t, server.URL)
	if err := m.s.userMessage("first", nil); err != nil {
		t.Fatal(err)
	}
	args := fmt.Sprintf(`{"requests":[{"url":"%s","prompt":"Read"}]}`, server.URL)
	cmd := m.startTools(&toolBatch{calls: []acf.ToolCall{
		{ID: "a", Function: acf.Function{Name: "fetch_web_content", Arguments: args}},
		{ID: "b", Function: acf.Function{Name: "ask_question", Arguments: `{"question":"Q","options":["A","B"]}`}},
	}})
	done := make(chan tea.Msg, 1)
	// Let the event loop keep receiving keyboard input during the fetch.
	go func() { done <- cmd() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not start")
	}
	steer(t, m, "second")
	steer(t, m, "third")
	if !strings.Contains(m.View(), "Pending messages: 2") {
		t.Fatal("missing pending message count")
	}
	close(release)
	_, next := m.Update(<-done)
	driveChat(t, m, next)
	if requests.Load() != 1 || m.question != nil || m.status != "" || m.progress != (toolProgress{}) {
		t.Fatal("incorrect tool continuation", requests.Load(), m.status)
	}
}

// TestSteerBeforeQuestionDisplay delays delivery of a question already
// waiting on the UI. Superseding it must release the worker exactly once.
func TestSteerBeforeQuestionDisplay(t *testing.T) {
	m := steerChat(t, toolServer(t, nil, "redirect"))
	if err := m.s.userMessage("first", nil); err != nil {
		t.Fatal(err)
	}
	call := acf.ToolCall{ID: "ask", Function: acf.Function{Name: "ask_question", Arguments: `{"question":"Q","options":["A","B"]}`}}
	question := m.startTools(&toolBatch{calls: []acf.ToolCall{call}})()
	steer(t, m, "redirect")
	_, cmd := m.Update(question)
	if m.question != nil || cmd == nil {
		t.Fatal("stale question captured the composer")
	}
	driveChat(t, m, cmd)
	if len(m.s.turns) != 5 || m.s.turns[3].Content != "redirect" || m.s.turns[4].Content != "done" {
		t.Fatal("lost continuation after dismissing the stale question", m.status)
	}
}

// TestSteerDuringCompaction covers Codex's steer_during_compaction_is_sent_after_compaction
// and terminal_compaction_error_does_not_retry_pending_input. A failed summary
// must leave the input available without triggering another automatic attempt.
func TestSteerDuringCompaction(t *testing.T) {
	for _, outcome := range []string{"success", "error"} {
		// Gate the actual summary HTTP response so Enter arrives during compaction.
		t.Run(outcome, func(t *testing.T) {
			started, release := make(chan struct{}), make(chan struct{})
			var requests atomic.Int32
			// Check that only the post-summary request contains the steer.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Tools []json.RawMessage
					Input []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if requests.Add(1) == 1 {
					if len(body.Tools) != 0 || len(body.Input) != 1 || !strings.Contains(body.Input[0].Content, "old content") {
						t.Error("expected a summary request")
					}
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						t.Error("steer cancelled compaction")
						return
					}
					if outcome == "error" {
						http.Error(w, "summary failed", http.StatusBadRequest)
						return
					}
					completeCompactionResponse(w, "handoff", 0)
					return
				}
				if len(body.Input) != 3 || !strings.Contains(body.Input[0].Content, "handoff") ||
					body.Input[1].Content != "keep" || body.Input[2].Role != "user" || body.Input[2].Content != "redirect" {
					t.Error("the first post-summary request must contain the summary, tail and steer")
				}
				completeCompactionResponse(w, "done", 0)
			}))
			t.Cleanup(server.Close)
			m := steerChat(t, server.URL)
			// Leave room for one summary request while the full chat exceeds its budget.
			m.contextState.limit = 9000
			instructions := "Fixture instructions."
			m.contextState.instructions = &instructions
			for _, text := range []string{strings.Repeat("old content with details ", 900), "keep"} {
				if err := m.s.userMessage(text, nil); err != nil {
					t.Fatal(err)
				}
			}
			cmd := m.send(true)
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("compaction did not start")
			}
			steer(t, m, "redirect")
			close(release)
			driveChat(t, m, cmd)
			if outcome == "error" {
				if requests.Load() != 1 || m.s.summary != nil || m.status == "" || len(m.s.turns) != 3 || m.s.turns[2].Content != "redirect" {
					t.Fatal("failed compaction retried or lost user input", m.status)
				}
			} else if requests.Load() != 2 || m.s.summary == nil || m.status != "" {
				t.Fatal("expected a single continuation after compaction", requests.Load(), m.status)
			}
		})
	}
}

// TestSteerAtCompletion exercises both sides of the final event race.
// A buffered text answer is complete, a buffered tool call is no longer
// authorized to start, and Esc takes precedence over automatic continuation.
func TestSteerAtCompletion(t *testing.T) {
	for _, kind := range []string{"text", "tool", "stop"} {
		// Deliver the terminal event only after the key events, without sleeps.
		t.Run(kind, func(t *testing.T) {
			m := steerChat(t, toolServer(t, nil, "redirect"))
			if err := m.s.userMessage("first", nil); err != nil {
				t.Fatal(err)
			}
			m.beginWork()
			end := chunk{done: true, a: api.Reply{Text: "finished"}}
			steer(t, m, "redirect")
			switch kind {
			case "tool":
				end.a = api.Reply{Calls: []api.ToolCall{{ID: "stale", Name: "read_files", Arguments: `{"files":[]}`}}}
			case "stop":
				m.Update(tea.KeyMsg{Type: tea.KeyEsc})
			}
			_, cmd := m.Update(end)
			if kind == "stop" {
				if cmd != nil || m.busy || len(m.s.turns) != 2 || m.s.turns[1].Content != "redirect" {
					t.Fatal("Esc restarted work or lost input")
				}
				_, cmd = m.Update(tea.KeyMsg{Type: tea.KeyCtrlR})
			}
			driveChat(t, m, cmd)
			turns := m.s.turns
			if kind == "text" {
				if len(turns) != 4 || turns[1].Content != "finished" {
					t.Fatal("completed answer lost")
				}
				turns = turns[1:]
			}
			if len(turns) != 3 || turns[1].Content != "redirect" || turns[2].Content != "done" || m.pending != nil {
				t.Fatal("stale call or lost steer", m.status)
			}
		})
	}
}
