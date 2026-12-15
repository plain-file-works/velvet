package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"velvet/internal/api"
	"velvet/internal/compaction"
)

// writeCompactionEvent sends one JSON event in the same SSE framing as Responses.
func writeCompactionEvent(w http.ResponseWriter, event obj) {
	fmt.Fprintf(w, "data: %s\n\n", raw(event))
}

// completeCompactionResponse writes finished text and its input usage for a mock stream.
func completeCompactionResponse(w http.ResponseWriter, text string, usage int) {
	writeCompactionEvent(w, obj{
		"type": "response.completed", "response": obj{
			"output": []obj{{"type": "message", "role": "assistant", "content": []obj{{"type": "output_text", "text": text}}}},
			"usage":  obj{"input_tokens": usage},
		},
	})
}

// compactionUserInput builds compactable input with one journal message per user prompt.
func compactionUserInput(texts ...string) []api.Message {
	var input []api.Message
	for _, text := range texts {
		input = append(input, api.Message{Role: "user", Content: api.Content{Text: text}})
	}
	return input
}

// TestFailedSummarizerPreservesArchive checks that an empty or interrupted
// summary leaves the previously saved checkpoint usable after reopening.
func TestFailedSummarizerPreservesArchive(t *testing.T) {
	for _, kind := range []string{"reasoning only", "cancel after partial output"} {
		// Use separate archives because each scenario checks the full on-disk bytes.
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "compaction.acf.zip")
			s, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			// Close the active fixture when the test exits, including after reopening.
			defer func() { s.file.Close() }()
			// write adds a completed journal message and stops on a fixture failure.
			write := func(role, text string) {
				t.Helper()
				if err := s.message(role, text, "test"); err != nil {
					t.Fatal(err)
				}
			}
			write("user", strings.Repeat("earlier context ", 500))
			write("user", "Keep this intermediate request.")
			input, err := s.inputFor()
			if err != nil {
				t.Fatal(err)
			}
			var window compaction.Window
			// Seed a valid, distinct summary through the normal compaction and save path.
			seed := compaction.Agentic{Generate: func(_ context.Context, _, _ string) (string, error) {
				return "Prior valid handoff.", nil
			}}
			if _, err := window.Prepare(context.Background(), seed, input, modelAdapter("responses", "", "").EstimateMessage, 12000, 250, true); err != nil {
				t.Fatal(err)
			}
			prior := window.Checkpoint()
			if _, err := s.saveCompaction(prior); err != nil {
				t.Fatal(err)
			}
			prior = s.compactWindow().Checkpoint()
			write("assistant", strings.Repeat("new context requiring compaction ", 1600))
			write("user", "Continue with the same task.")
			input, err = s.inputFor()
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			var summaries, continuations atomic.Int32
			// Feed a reasoning-only completion or interrupt an incomplete text stream.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Tools json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Tools != nil {
					continuations.Add(1)
					completeCompactionResponse(w, "Unexpected continuation.", 0)
					return
				}
				summaries.Add(1)
				if kind == "reasoning only" {
					writeCompactionEvent(w, obj{"type": "response.completed", "response": obj{"output": []obj{{"type": "reasoning", "encrypted_content": "thinking"}}}})
					return
				}
				writeCompactionEvent(w, obj{"type": "response.output_text.delta", "delta": "Incomplete handoff."})
				// Flush the partial output before cancelling and leaving the stream unfinished.
				w.(http.Flusher).Flush()
				cancel()
				<-r.Context().Done()
			}))
			defer server.Close()
			state := requestContext{limit: 12000, window: s.compactWindow(), saveCompaction: s.saveCompaction}
			// Ignore chat deltas because this test asserts the saved transcript and wire requests.
			_, err = respond(ctx, server.URL, "", "test", s.workingDir(), input, func(streamDelta) {}, &state)
			if kind == "reasoning only" && (err == nil || !strings.Contains(err.Error(), "empty completed response")) {
				t.Fatalf("reasoning-only summary returned %v", err)
			}
			if kind != "reasoning only" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled summary returned %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || summaries.Load() != 1 || continuations.Load() != 0 {
				t.Fatalf("failed summary changed the archive or sent a continuation: %v", err)
			}
			if err := s.file.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			s = reopened
			if !reflect.DeepEqual(s.compactWindow().Checkpoint(), prior) {
				t.Fatal("reopened archive lost its previous checkpoint")
			}
		})
	}
}

// captureBudget records the effective limit seen by a summary strategy.
type captureBudget struct {
	limit int
}

// Compact records the current input budget and returns a small valid handoff.
func (s *captureBudget) Compact(_ context.Context, _, _ []api.Message, limit int) ([]api.Message, error) {
	s.limit = limit
	return []api.Message{compaction.Summary("Context summary:\n\nHandoff.")}, nil
}

// testChatRequest builds the default request envelope for token-budget fixtures.
func testChatRequest(t *testing.T, model, workingDir string) api.Request {
	t.Helper()
	instructions, err := chatInstructions(workingDir, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return chatRequest(model, instructions, "")
}

// TestCompactionCalibratesFromCompletedUsage checks decisions on the next
// request and the exact budget handed to the strategy after an undercount.
func TestCompactionCalibratesFromCompletedUsage(t *testing.T) {
	workingDir := t.TempDir()
	model := "test"
	overhead := api.EstimateJSON(wireBody(t, testChatRequest(t, model, workingDir)))
	limit := 4 * (overhead + 4000)
	previous := compactionUserInput("Measure this short request.")
	estimated := overhead + compaction.EstimateMessages(previous, modelAdapter("responses", "", "").EstimateMessage)
	// Bring the next request to roughly half the nominal limit, where only a
	// calibrated limit can bring it past the trigger.
	next := compactionUserInput(strings.Repeat("x", (limit/2-overhead)*3), "Continue.")
	for _, scenario := range []struct {
		name       string
		reported   int
		wantBudget int
	}{
		{name: "exact", reported: estimated},
		{name: "lower", reported: estimated / 2},
		{name: "undercounted", reported: 2 * estimated, wantBudget: limit / 2},
		{name: "fourfold cap", reported: 100 * estimated, wantBudget: limit / 4},
	} {
		// Each provider reports a distinct usage for the same first request.
		t.Run(scenario.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				completeCompactionResponse(w, "Done.", scenario.reported)
			}))
			defer server.Close()
			strategy := &captureBudget{}
			state := requestContext{limit: limit, strategy: strategy}
			// Ignore deltas because the assertions cover paired usage and the next budget.
			discard := func(streamDelta) {}
			if _, err := respond(context.Background(), server.URL, "", model, workingDir, previous, discard, &state); err != nil ||
				state.previousEstimate != estimated || state.previousUsage != scenario.reported || strategy.limit != 0 {
				t.Fatalf("first request did not capture its estimate and usage: %v", err)
			}
			if _, err := respond(context.Background(), server.URL, "", model, workingDir, next, discard, &state); err != nil ||
				strategy.limit != scenario.wantBudget {
				t.Fatalf("strategy received limit %d, want %d (%v)", strategy.limit, scenario.wantBudget, err)
			}
		})
	}
}

// TestSummaryOutputLimitByConnection checks the actual summarizer request,
// including every chunk when the older transcript needs several requests.
func TestSummaryOutputLimitByConnection(t *testing.T) {
	for _, scenario := range []struct {
		name, connection string
		limit, want      int
	}{
		{name: "ChatGPT OAuth", connection: "chatgpt", limit: 12000},
		{name: "compatible", connection: "responses", limit: 12000, want: 1200},
		{name: "compatible ceiling", connection: "responses", limit: 100000, want: 8192},
	} {
		// Use the provider's request body to distinguish summaries from ordinary replies.
		t.Run(scenario.name, func(t *testing.T) {
			var summaries, continuations atomic.Int32
			override := "Use the archive's instructions."
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Instructions    string
					Tools           json.RawMessage
					Reasoning       *struct{ Effort string }
					MaxOutputTokens *int `json:"max_output_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Tools == nil {
					summaries.Add(1)
					if body.Instructions == "" || body.Instructions == override || body.Reasoning != nil {
						t.Error("summary request inherited chat options")
					}
					if scenario.want == 0 && body.MaxOutputTokens != nil ||
						scenario.want != 0 && (body.MaxOutputTokens == nil || *body.MaxOutputTokens != scenario.want) {
						t.Errorf("wrong output cap for %s", scenario.connection)
					}
				} else {
					continuations.Add(1)
					if body.Instructions != override {
						t.Error("ordinary reply did not use the override after compaction")
					}
					if body.Reasoning == nil || body.Reasoning.Effort != "high" {
						t.Error("ordinary reply did not use the selected effort after compaction")
					}
					if body.MaxOutputTokens != nil {
						t.Error("summary limit applied to the ordinary reply")
					}
				}
				completeCompactionResponse(w, "Done.", 0)
			}))
			defer server.Close()
			input := compactionUserInput(strings.Repeat("x", 3*scenario.limit), "Continue.")
			state := requestContext{limit: scenario.limit, systemPromptOverride: &override,
				profile: connectionConfig{Type: scenario.connection, ReasoningEffort: map[string]string{"test": "high"}}}
			// Ignore estimates because the server checks the exact outbound fields.
			if _, err := respond(context.Background(), server.URL, "", "test", t.TempDir(), input, func(streamDelta) {}, &state); err != nil ||
				summaries.Load() == 0 || continuations.Load() != 1 {
				t.Fatalf("summary and continuation did not complete: %v", err)
			}
		})
	}
}

// TestArchiveSystemPromptOverride checks archived rules before and after reopening
// and verifies that a complete override takes precedence even when empty.
func TestArchiveSystemPromptOverride(t *testing.T) {
	for _, scenario := range []struct {
		name, text string
		present    bool
	}{
		{name: "default"},
		{name: "verbatim", text: "  Answer briefly.\r\nПривет!\n\n", present: true},
		{name: "empty", present: true},
	} {
		// Each fixture models an archive the user edited with an external ZIP tool.
		t.Run(scenario.name, func(t *testing.T) {
			var data bytes.Buffer
			z := zip.NewWriter(&data)
			const conversationRules = "Follow the conversation fixture."
			entries := map[string]string{"meta/format_version": "0.1.0", "conversation.jsonl": "", "AGENTS.md": conversationRules}
			if scenario.present {
				entries["meta/system_prompt_override"] = scenario.text
			}
			for name, content := range entries {
				part, err := z.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte(content)); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			path := filepath.Join(dir, "chat.acf.zip")
			if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			rulesPath := filepath.Join(dir, "AGENTS.md")
			if scenario.present {
				// An override bypasses rule loading even when the path is unreadable as a file.
				if err := os.Mkdir(rulesPath, 0700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(rulesPath, []byte("Follow the project fixture."), 0600); err != nil {
				t.Fatal(err)
			}
			// Export the exact instructions before opening the archive for writing.
			profile := connectionConfig{Name: "Test", Type: "responses", Model: "test"}
			var exported bytes.Buffer
			if err := writeContext(&exported, path, dir, config{Active: profile.Name, Connections: []connectionConfig{profile}}); err != nil {
				t.Fatal(err)
			}
			var preview struct{ Instructions *string }
			if err := json.Unmarshal(exported.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			ruleTail := "## Conversation AGENTS.md\n" + conversationRules + "\n\n## Workspace AGENTS.md\nFollow the project fixture."
			if preview.Instructions == nil || scenario.present && *preview.Instructions != scenario.text ||
				!scenario.present && !strings.HasSuffix(*preview.Instructions, ruleTail) {
				t.Fatalf("wrong instructions in %s export", scenario.name)
			}
			var received atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Instructions *string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Instructions == nil || *body.Instructions != *preview.Instructions {
					t.Errorf("wrong instructions in %s request", scenario.name)
				}
				received.Add(1)
				completeCompactionResponse(w, "Done.", 0)
			}))
			defer server.Close()
			for _, question := range []string{"Begin.", "Continue after reopening."} {
				s, err := openSession(path)
				if err != nil {
					t.Fatal(err)
				}
				m := ui{s: s, endpoint: server.URL, connectionType: "responses", model: "test",
					profile: connectionConfig{MaxInputTokens: map[string]int{"test": 120000}}, draft: []rune(question)}
				m.Init()
				for cmd := m.send(false); m.busy && cmd != nil; {
					_, cmd = m.Update(cmd())
				}
				if err := s.file.Close(); err != nil {
					t.Fatal(err)
				}
				if m.fatal != nil || m.status != "" || m.busy {
					t.Fatalf("chat send failed: %v, status %q", m.fatal, m.status)
				}
			}
			if got := received.Load(); got != 2 {
				t.Fatalf("received %d requests, want 2", got)
			}
		})
	}
}

// TestCompactionTriggerUsesFullRequest verifies the exact threshold through
// respond, including the system instructions and advertised tool definitions.
func TestCompactionTriggerUsesFullRequest(t *testing.T) {
	const model = "test"
	const limit = 12000
	workingDir := t.TempDir()
	request := testChatRequest(t, model, workingDir)
	overhead := api.EstimateJSON(wireBody(t, request))
	blank := compactionUserInput("", "Continue.")
	// Three ASCII bytes add exactly one estimated token to this text item.
	// Size the first message so the populated request reaches the trigger.
	oldLength := 3 * (limit*9/10 - overhead - compaction.EstimateMessages(blank, modelAdapter("responses", "", "").EstimateMessage))
	if oldLength < 3 {
		t.Fatal("request metadata leaves no room for the threshold fixture")
	}
	for _, scenario := range []struct {
		name         string
		length, want int
	}{
		{name: "one token below", length: oldLength - 3},
		{name: "exact threshold", length: oldLength, want: 1},
	} {
		// Each request starts with the same metadata and no usage calibration.
		t.Run(scenario.name, func(t *testing.T) {
			var summaryRequests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Instructions string
					Tools        json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Tools == nil {
					summaryRequests.Add(1)
				} else if body.Instructions == "" || len(body.Tools) <= 2 {
					t.Error("chat request omitted its instructions or tool definitions")
				}
				completeCompactionResponse(w, "Handoff.", 0)
			}))
			defer server.Close()
			state := requestContext{limit: limit}
			input := compactionUserInput(strings.Repeat("x", scenario.length), "Continue.")
			// Ignore deltas and count the summary requests received by the provider.
			_, err := respond(context.Background(), server.URL, "", model, workingDir, input, func(streamDelta) {}, &state)
			if err != nil || int(summaryRequests.Load()) != scenario.want {
				t.Fatalf("received %d summary requests, want %d (%v)", summaryRequests.Load(), scenario.want, err)
			}
		})
	}
}

// TestOverflowAfterPruning checks two cuts during one send. The second cut
// uses the messages left in the archive by the first, and reopening projects
// the same request that the recovered call actually sent.
func TestOverflowAfterPruning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pruned.acf.zip")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the currently open archive locked until the scenario completes.
	defer func() { s.file.Close() }()
	const (
		older  = "FIRST-PREFIX"
		middle = "SECOND-PREFIX"
		recent = "RECENT-TAIL"
	)
	for _, text := range []string{
		older + strings.Repeat("x", 34500),
		middle + strings.Repeat("y", 24000),
		recent + strings.Repeat("z", 3000),
		"Continue.",
	} {
		if err := s.message("user", text, ""); err != nil {
			t.Fatal(err)
		}
	}
	input, err := s.inputFor()
	if err != nil {
		t.Fatal(err)
	}
	var summaries, chats atomic.Int32
	wire := make(chan []json.RawMessage, 1)
	// Reject the first compacted chat request to make respond take a second cut.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools json.RawMessage
			Input []json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		text := string(raw(body.Input))
		if body.Tools == nil {
			switch summaries.Add(1) {
			case 1:
				if !strings.Contains(text, older) || strings.Contains(text, middle) {
					t.Error("first summary received the wrong prefix")
				}
				completeCompactionResponse(w, "first-handoff", 0)
			case 2:
				if !strings.Contains(text, "first-handoff") || !strings.Contains(text, middle) || strings.Contains(text, older) {
					t.Error("second summary did not combine the first handoff and the next prefix")
				}
				completeCompactionResponse(w, "second-handoff", 0)
			default:
				t.Error("unexpected additional summary")
			}
			return
		}
		switch chats.Add(1) {
		case 1:
			if !strings.Contains(text, "first-handoff") || !strings.Contains(text, middle) || strings.Contains(text, older) {
				t.Error("first projection did not preserve the correct tail")
			}
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"code":"context_length_exceeded","message":"Input exceeds the context window."}}`)
		case 2:
			if !strings.Contains(text, "second-handoff") || !strings.Contains(text, recent) || strings.Contains(text, middle) {
				t.Error("retry used the wrong summary or tail")
			}
			wire <- body.Input
			completeCompactionResponse(w, "Done.", 0)
		default:
			t.Error("unexpected additional continuation")
		}
	}))
	defer server.Close()
	limit := api.EstimateJSON(wireBody(t, testChatRequest(t, "test", s.workingDir()))) + 16000
	state := requestContext{limit: limit, window: s.compactWindow(), saveCompaction: s.saveCompaction}
	// Ignore estimates and inspect the actual requests and saved archive.
	if _, err := respond(context.Background(), server.URL, "", "test", s.workingDir(), input, func(streamDelta) {}, &state); err != nil ||
		summaries.Load() != 2 || chats.Load() != 2 {
		t.Fatalf("expected one retry after the initial compaction: %v", err)
	}
	want := <-wire
	if len(s.turns) != 2 || s.summary == nil || s.summary.Covered != 0 {
		t.Fatal("the second cut did not remove its prefix from the live session")
	}
	// Scroll to the leading summary above the long retained message.
	chat := ui{s: s, width: 80, height: 24}
	chat.scroll.Delta = 100
	if !strings.Contains(chat.View(), "Earlier messages removed") {
		t.Fatal("chat did not show that compaction pruned the journal")
	}
	if err := s.file.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	replay, err := s.inputFor()
	if err != nil {
		t.Fatal(err)
	}
	window := s.compactWindow()
	got, err := window.Prepare(context.Background(), nil, replay, modelAdapter("responses", "", "").EstimateMessage, limit, 0, false)
	if err != nil || !reflect.DeepEqual(wireItems(t, got), want) {
		t.Fatalf("reopened chat projected a different input: %v", err)
	}
	journal := savedJournal(t, path)
	if strings.Contains(journal, older) || strings.Contains(journal, middle) ||
		strings.Contains(journal, "first-handoff") || strings.Contains(journal, "prefix_sha256") {
		t.Fatal("compacted source history or a legacy hash remains in the journal")
	}
}

// TestSummaryRecoversFromOutputLimit verifies the compatible-provider retry,
// the reported terminal reason, and that only complete summaries are saved.
func TestSummaryRecoversFromOutputLimit(t *testing.T) {
	for _, scenario := range []struct {
		name, retryReason, wantError string
		wantSummaries, wantChats     int32
	}{
		{name: "budget increase completes summary", wantSummaries: 2, wantChats: 1},
		{name: "second budget rejection", retryReason: "max_output_tokens", wantError: "response.incomplete: max_output_tokens", wantSummaries: 2},
		{name: "content filter", retryReason: "content_filter", wantError: "response.incomplete: content_filter", wantSummaries: 1},
	} {
		// Run each outcome against an isolated Responses endpoint and request state.
		t.Run(scenario.name, func(t *testing.T) {
			var summaries, chats, saved atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Tools           json.RawMessage
					MaxOutputTokens int `json:"max_output_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.Tools != nil {
					chats.Add(1)
					if saved.Load() != 1 {
						t.Error("continuation arrived before the completed summary was saved")
					}
					completeCompactionResponse(w, "Done.", 0)
					return
				}
				if saved.Load() != 0 {
					t.Error("an incomplete summary was saved")
				}
				attempt := summaries.Add(1)
				wantLimit, reason := 800, "max_output_tokens"
				if attempt > 1 {
					wantLimit, reason = 8192, scenario.retryReason
				} else if scenario.retryReason == "content_filter" {
					reason = scenario.retryReason
				}
				if body.MaxOutputTokens != wantLimit {
					t.Errorf("summary attempt %d output budget = %d, want %d", attempt, body.MaxOutputTokens, wantLimit)
				}
				if reason == "" {
					completeCompactionResponse(w, "Finished handoff.", 0)
					return
				}
				writeCompactionEvent(w, obj{"type": "response.output_text.delta", "delta": "Partial handoff."})
				writeCompactionEvent(w, obj{"type": "response.incomplete", "response": obj{
					"incomplete_details": obj{"reason": reason},
				}})
			}))
			defer server.Close()
			state := requestContext{limit: 8000, profile: connectionConfig{Type: "responses"}}
			// Record the completion boundary without touching an existing archive.
			state.saveCompaction = func(checkpoint compaction.Checkpoint) (int, error) {
				if len(checkpoint.Replacement) != 1 || !strings.Contains(checkpoint.Replacement[0].Text, "Finished handoff.") {
					t.Error("attempted to save an unfinished summary")
				}
				saved.Add(1)
				return 0, nil
			}
			input := compactionUserInput(strings.Repeat("x", 15000), "Continue.")
			// UI deltas are irrelevant to the summary request sequence.
			_, err := respond(context.Background(), server.URL, "", "test", t.TempDir(), input, func(streamDelta) {}, &state)
			if scenario.wantError == "" && err != nil || scenario.wantError != "" && (err == nil || !strings.Contains(err.Error(), scenario.wantError)) {
				t.Fatalf("request error = %v, want %q", err, scenario.wantError)
			}
			if summaries.Load() != scenario.wantSummaries || chats.Load() != scenario.wantChats || saved.Load() != scenario.wantChats {
				t.Fatalf("summaries=%d continuations=%d saved=%d", summaries.Load(), chats.Load(), saved.Load())
			}
		})
	}
}
