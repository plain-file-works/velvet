package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/compaction"
	"velvet/internal/tools"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"github.com/pelletier/go-toml/v2"
)

// respond runs a request fixture without interactive steering. The caller's
// cancellation applies to both summary generation and the final reply.
func respond(ctx context.Context, url, key, model, workingDir string, input []api.Message, delta func(streamDelta), state *requestContext) (api.Reply, error) {
	return streamTurn(ctx, ctx, url, key, model, workingDir, input, delta, state)
}

// TestChatDelete removes the character at the cursor without moving it.
// A delete at the end preserves the remaining draft.
func TestChatDelete(t *testing.T) {
	m := &ui{draft: []rune("абв"), pos: 1}
	m.Update(tea.KeyMsg{Type: tea.KeyDelete})
	if string(m.draft) != "ав" || m.pos != 1 {
		t.Fatalf("wrong forward delete: %q at %d", m.draft, m.pos)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnd})
	m.Update(tea.KeyMsg{Type: tea.KeyDelete})
	if string(m.draft) != "ав" || m.pos != 2 {
		t.Fatalf("delete at end changed the draft: %q at %d", m.draft, m.pos)
	}
}

// message seeds a plain journal record through the same commit path used by
// the application, without running a model request.
func (s *session) message(role, text, model string) error {
	record := acf.NewRecord(acf.Message{Role: role, Content: text}, model)
	return s.commitMessages([]acf.Record{record}, nil)
}

// TestCopyContinuesIndependently continues a copied conversation through a test Responses endpoint
// and checks the original bytes.
func TestCopyContinuesIndependently(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Original.acf.zip")
	dst := filepath.Join(dir, "Copy with spaces.acf.zip")
	s, e := openSession(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.message("user", "Hello", ""); e != nil {
		t.Fatal(e)
	}
	if _, e = openSession(src); e == nil {
		t.Fatal("second writer accepted")
	}
	s.file.Close()
	b, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(dst, b, 0600); e != nil {
		t.Fatal(e)
	}
	s, e = openSession(dst)
	if e != nil {
		t.Fatal(e)
	}
	// Check the copy's request fields, then return a streamed and completed reply.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}
		var wantTools []any
		if err := json.Unmarshal(raw(tools.Available), &wantTools); err != nil {
			t.Error(err)
		}
		wantTools = append(wantTools, map[string]any{"type": "web_search"})
		if !reflect.DeepEqual(body["tools"], wantTools) {
			t.Error("request must advertise every registered tool")
		}
		instructions, _ := body["instructions"].(string)
		if !strings.Contains(instructions, "Working Directory: "+filepath.Dir(dst)+"\n") || strings.Contains(instructions, "# Plan / Act Modes") {
			t.Error("incorrect system instructions")
		}
		if body["store"] != false || body["stream"] != true || body["previous_response_id"] != nil || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("unexpected request")
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"test\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Hi\"}]}]}}\n\n")
	}))
	defer srv.Close()
	var streamed string
	input, e := s.inputFor()
	if e != nil {
		t.Fatal(e)
	}
	// Collect only visible text to compare the provider's delta with its completed reply.
	a, e := respond(context.Background(), srv.URL, "test", "test", s.workingDir(), input, func(d streamDelta) { streamed += d.Text }, nil)
	if e != nil || streamed != "Hi" || a.Text != "Hi" {
		t.Fatalf("%v %q", e, streamed)
	}
	if e = s.message("assistant", a.Text, a.Model); e != nil {
		t.Fatal(e)
	}
	s.file.Close()
	s, e = openSession(dst)
	if e != nil {
		t.Fatal(e)
	}
	defer s.file.Close()
	input, e = s.inputFor()
	if e != nil {
		t.Fatal(e)
	}
	if len(input) != 2 || s.lines[1].Text != "Hi" {
		t.Fatal("replay lost answer")
	}
	after, e := os.ReadFile(src)
	if e != nil || string(after) != string(b) {
		t.Fatal("original changed")
	}
}

// TestIncompleteStream verifies that a truncated event stream cannot be mistaken for a completed
// reply.
func TestIncompleteStream(t *testing.T) {
	// Send a delta and close the stream before a completion event arrives.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
	}))
	defer srv.Close()
	// Ignore the deltas so the assertion can focus on the request error.
	_, e := respond(context.Background(), srv.URL, "test", "test", ".", nil, func(streamDelta) {}, nil)
	if e == nil {
		t.Fatal("partial response accepted")
	}
}

// Renaming a closed archive changes the title shown on the next open.
func TestRenamedChatTitle(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "Original.acf.zip")
	s, err := openSession(src)
	if err != nil {
		t.Fatal(err)
	}
	s.file.Close()
	dst := filepath.Join(dir, "Новая тема.acf.zip")
	if err := os.Rename(src, dst); err != nil {
		t.Fatal(err)
	}
	s, err = openSession(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	m := ui{s: s, width: 80, height: 24}
	header, _, _ := strings.Cut(m.View(), "\n")
	if !strings.Contains(header, "Новая тема") || strings.Contains(header, ".acf.zip") {
		t.Fatal(header)
	}
}

// Verify both wire requests, including the separation between summary text and chat output.
func TestRespondCompactsBeforeContinuation(t *testing.T) {
	old := strings.Repeat("older history ", 9000)
	input := compactionUserInput(old, "continue")
	summaries, continuations := 0, 0
	// Distinguish requests for a summary from requests that continue the conversation.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		text := "handoff"
		if string(body["store"]) != "false" {
			t.Error("request must be stateless")
		}
		if body["tools"] == nil {
			summaries++
			if !strings.Contains(string(body["input"]), "older history") {
				t.Error("missing source material")
			}
		} else {
			continuations++
			content := string(body["input"])
			if !strings.Contains(content, "Context summary:") || !strings.Contains(content, "continue") || strings.Contains(content, "older history") {
				t.Error("unexpected projected input")
			}
			text = "continued"
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}]}}\n\n", text, text)
	}))
	defer srv.Close()
	state := requestContext{limit: 30000}
	for range 2 {
		var streamed string
		// Capture the visible continuation on each attempt, across both fresh and cached summaries.
		_, err := respond(context.Background(), srv.URL, "test", "test", ".", input, func(s streamDelta) { streamed += s.Text }, &state)
		if err != nil || streamed != "continued" {
			t.Fatalf("continuation: %q %v", streamed, err)
		}
		if continuations == 1 && summaries == 0 {
			t.Fatal("missing compaction")
		}
	}
	if continuations != 2 || summaries != 2 {
		t.Fatalf("expected two summary chunks and two continuations, got %d/%d", summaries, continuations)
	}
}

// TestRespondOverflowRecovery exercises real HTTP and SSE rejections against
// a conversation below the local trigger. It checks the one-retry limit and
// that unsafe or unrelated failures leave the journal without a new summary.
func TestRespondOverflowRecovery(t *testing.T) {
	const (
		overflowHTTP = `{"error":{"code":"context_length_exceeded","message":"Input exceeds the context window."}}`
		overflowSSE  = "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"Input is too large.\"}}}\n\n"
		completed    = "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":123},\"output\":[{\"type\":\"message\",\"content\":[{\"text\":\"done\"}]}]}}\n\n"
	)
	for _, scenario := range []struct {
		name, body  string
		status      int
		rejectRetry bool
		onlyLatest  bool
		recovers    bool
		wantError   bool
	}{
		{name: "HTTP error code", status: 400, body: overflowHTTP, recovers: true},
		{name: "HTTP reason without code", status: 400, body: `{"error":{"code":400,"message":"Prompt is too long."}}`, recovers: true},
		{name: "stream error", body: overflowSSE, recovers: true},
		{name: "second overflow", status: 400, body: overflowHTTP, recovers: true, rejectRetry: true, wantError: true},
		{name: "ordinary request error", status: 400, body: `{"error":{"message":"Invalid model."}}`, wantError: true},
		{name: "overflow after output", body: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" + overflowSSE, wantError: true},
		{name: "overflow after server-side search", body: "data: {\"type\":\"response.web_search_call.in_progress\"}\n\n" + overflowSSE, wantError: true},
		{name: "no earlier message", status: 400, body: overflowHTTP, onlyLatest: true, wantError: true},
	} {
		// Give each rejection its own archive and fake Responses endpoint.
		t.Run(scenario.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "overflow.acf.zip")
			s, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.file.Close()
			const latest = "KEEP-LATEST"
			if !scenario.onlyLatest {
				if err := s.message("user", "OLD-PREFIX "+strings.Repeat("old history ", 800), ""); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.message("user", latest, ""); err != nil {
				t.Fatal(err)
			}
			input, err := s.inputFor()
			if err != nil {
				t.Fatal(err)
			}
			var attempts, summaries, saved atomic.Int32
			// Reject the first chat request, answer the summarizer and inspect
			// the smaller chat retry after its summary reaches the archive.
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Input json.RawMessage
					Tools json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				content := string(body.Input)
				if len(body.Tools) == 0 {
					summaries.Add(1)
					if !strings.Contains(content, "OLD-PREFIX") || strings.Contains(content, latest) {
						t.Error("the summarizer received the wrong range")
					}
					fmt.Fprint(w, completed)
					return
				}
				if attempts.Add(1) == 1 {
					if strings.Contains(content, "Context summary:") || strings.Count(content, latest) != 1 {
						t.Error("the first request must contain the unsummarized input")
					}
					if scenario.status != 0 {
						w.WriteHeader(scenario.status)
					}
					fmt.Fprint(w, scenario.body)
					return
				}
				if saved.Load() != 1 || !strings.Contains(content, "Context summary:") || strings.Contains(content, "OLD-PREFIX") || strings.Count(content, latest) != 1 {
					t.Error("the retry must use the durably saved summary and the original latest prompt")
				}
				if scenario.rejectRetry {
					w.WriteHeader(400)
					fmt.Fprint(w, overflowHTTP)
					return
				}
				fmt.Fprint(w, completed)
			}))
			defer server.Close()

			state := requestContext{limit: 32000}
			// Save the handoff through the real archive before counting it.
			state.saveCompaction = func(checkpoint compaction.Checkpoint) (int, error) {
				dropped, err := s.saveCompaction(checkpoint)
				if err == nil {
					saved.Add(1)
				}
				return dropped, err
			}
			var estimates []int
			// Keep estimates for both attempts to verify the forced size reduction.
			result, err := respond(context.Background(), server.URL, "test", "test", s.workingDir(), input, func(update streamDelta) {
				if update.estimate.tokens > 0 {
					estimates = append(estimates, update.estimate.tokens)
				}
			}, &state)
			if (err != nil) != scenario.wantError {
				t.Fatalf("unexpected response: %+v, %v", result, err)
			}
			if scenario.recovers {
				if attempts.Load() != 2 || summaries.Load() != 1 || s.summary == nil || s.summary.Covered != 0 || len(s.turns) != 1 {
					t.Fatalf("attempts=%d summaries=%d saved=%v", attempts.Load(), summaries.Load(), s.summary != nil)
				}
				if len(estimates) != 2 || estimates[0] >= state.limit*9/10 || estimates[1] >= estimates[0] {
					t.Fatalf("the retry must be smaller even below the trigger: %v", estimates)
				}
				return
			}
			if attempts.Load() != 1 || summaries.Load() != 0 || s.summary != nil {
				t.Fatal("a failure without a safe retry changed the archive or submitted another request")
			}
		})
	}
}

// TestSummaryDisclosure exercises the viewport coordinates used by mouse input.
func TestSummaryDisclosure(t *testing.T) {
	s, err := openSession(filepath.Join(t.TempDir(), "chat.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	m := ui{s: s, width: 42, height: 15}
	m.Update(chunk{summary: "first detail\n" + strings.Repeat("middle ", 12) + "last detail"})
	if !strings.Contains(m.View(), "first detail") {
		t.Fatal("streaming summary hidden")
	}
	m.Update(chunk{summaryDone: true})
	view := m.View()
	if strings.Contains(view, "first detail") || !strings.Contains(view, "last detail") {
		t.Fatal("missing compact preview")
	}
	// clickHeader clicks the visible header away from its arrow to exercise the whole-row target.
	clickHeader := func(view, marker string) {
		t.Helper()
		for y, row := range strings.Split(view, "\n") {
			if strings.Contains(row, marker) {
				m.Update(tea.MouseMsg{Button: tea.MouseButtonLeft, Action: tea.MouseActionPress, X: m.width - 4, Y: y})
				return
			}
		}
		t.Fatalf("summary header %q is not visible", marker)
	}
	clickHeader(view, "▸")
	view = m.View()
	if !strings.Contains(view, "first detail") {
		t.Fatal("clicking the summary row did not expand it")
	}
	clickHeader(view, "▾")
	view = m.View()
	if strings.Contains(view, "first detail") || !strings.Contains(view, "▸") {
		t.Fatal("clicking the expanded summary row did not collapse it")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlT})
	if !strings.Contains(m.View(), "first detail") {
		t.Fatal("transcript omitted summary")
	}
}

// TestContextUsageHeader checks right alignment and visibility for the active model.
func TestContextUsageHeader(t *testing.T) {
	var generationRequests atomic.Int32
	// Serve the model catalog and return known usage for the subsequent generation request.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprint(w, `{"data":[{"id":"test-model","max_input_tokens":128000}]}`)
			return
		}
		generationRequests.Add(1)
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":18400},\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Hello\"}]}]}}\n\n")
	}))
	defer srv.Close()
	s, err := openSession(filepath.Join(t.TempDir(), "Long conversation title.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	m := ui{
		s: s, endpoint: srv.URL, mode: "Local", model: "test-model", width: 48, height: 16,
	}
	// header extracts the visible first row without terminal styling.
	header := func() string {
		first, _, _ := strings.Cut(m.View(), "\n")
		return ansi.Strip(first)
	}
	loadLimit := m.Init()
	if got := header(); !strings.HasSuffix(got, "Context —") {
		t.Fatalf("context indicator missing while the model limit loads: %q", got)
	}
	m.Update(loadLimit())
	if got := header(); !strings.Contains(got, "Context ~") || !strings.Contains(got, "/ 128k (~") || generationRequests.Load() != 0 {
		t.Fatalf("opening the chat did not show a local estimate: %q", got)
	}
	m.draft = []rune("Hello")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	_, cmd = m.Update(cmd())
	if got := header(); !m.busy || !strings.Contains(got, "Context ~") || !strings.Contains(got, "/ 128k (~") {
		t.Fatalf("missing estimate while the request is running: %q", got)
	}
	m.width = 12
	if got := header(); !strings.Contains(got, "~") || !strings.HasSuffix(got, "%") {
		t.Fatalf("narrow header lost the approximation marker: %q", got)
	}
	_, _ = m.Update(cmd())
	m.width = 48
	if got := header(); !strings.HasSuffix(got, "Context 18.4k / 128k (14%)") || ansi.StringWidth(got) != m.width-2 {
		t.Fatalf("server usage did not replace the estimate: %q", got)
	}
	m.width = 12
	if got := header(); !strings.HasSuffix(got, "14%") || ansi.StringWidth(got) != m.width-2 {
		t.Fatalf("narrow header lost the percentage: %q", got)
	}
	m.model = "another-model"
	if got := header(); !strings.HasSuffix(got, "Context —") {
		t.Fatalf("usage from the previous model remains visible: %q", got)
	}
}

// TestContextLimitOverride checks that a settings change updates the header and only the selected model.
func TestContextLimitOverride(t *testing.T) {
	dir := t.TempDir()
	s, err := openSession(filepath.Join(dir, "Example.acf.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	path := filepath.Join(dir, "config.toml")
	cfg := config{Active: "Local", Connections: []connectionConfig{
		{Name: "Local", Type: "responses", MaxInputTokens: map[string]int{"other": 16000}},
		{Name: "Proxy", Type: "responses", MaxInputTokens: map[string]int{"test": 64000}},
	}}
	writeSettingsFixture(t, path, cfg)
	m := ui{s: s, mode: "Local", model: "test", profile: cfg.Connections[0], width: 80, height: 20}
	m.contextState = requestContext{identity: m.contextIdentity(), limit: 128000, automaticLimit: 128000, previousUsage: 8000}
	for _, tc := range []struct {
		override int
		header   string
	}{
		{32000, "Context 8k / 32k (25%)"},
		{0, "Context 8k / 128k (6%)"},
	} {
		if err := m.saveContextLimit(path, tc.override); err != nil {
			t.Fatal(err)
		}
		if header, _, _ := strings.Cut(ansi.Strip(m.View()), "\n"); !strings.HasSuffix(header, tc.header) {
			t.Fatalf("unexpected header after setting %d: %q", tc.override, header)
		}
		var saved config
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := toml.Unmarshal(b, &saved); err != nil {
			t.Fatal(err)
		}
		local, proxy := saved.Connections[0].MaxInputTokens, saved.Connections[1].MaxInputTokens
		limit, set := local["test"]
		if limit != tc.override || set != (tc.override > 0) || local["other"] != 16000 || proxy["test"] != 64000 {
			t.Fatalf("incorrect saved limits: %v, %v", local, proxy)
		}
	}
}

// TestReplyPersistence checks that streaming leaves the saved question intact
// and that only a successful reply enters the model context after reopening.
func TestReplyPersistence(t *testing.T) {
	for _, kind := range []string{"success", "cancel", "error", "invalid call"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "chat.acf.zip")
			s, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.file.Close()
			if err := s.message("user", "Question", ""); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			_, cancel := context.WithCancel(t.Context())
			defer cancel()
			m := &ui{s: s, busy: true, cancel: cancel}
			for _, text := range []string{"first", " second"} {
				m.Update(chunk{text: text})
				now, err := os.Stat(path)
				if err != nil || !os.SameFile(before, now) {
					t.Fatal("delta replaced the archive")
				}
			}
			end := chunk{done: true, a: api.Reply{Text: m.partial}}
			switch kind {
			case "cancel":
				m.Update(tea.KeyMsg{Type: tea.KeyEsc})
				end.err = context.Canceled
			case "error":
				end.err = fmt.Errorf("broken stream")
			case "invalid call":
				end.a.Calls = []api.ToolCall{{Name: "read_files"}}
			}
			m.Update(end)
			if m.fatal != nil || m.partial != "" || m.pending != nil {
				t.Fatalf("unfinished stream: %+v", m.fatal)
			}
			if err := s.file.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := openSession(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.file.Close()
			role, turns := "interrupted", 1
			if kind == "success" {
				role, turns = "assistant", 2
			}
			if len(reopened.lines) != 2 || reopened.lines[1].Role != role || reopened.lines[1].Text != "first second" || len(reopened.turns) != turns {
				t.Fatalf("unexpected history: %+v", reopened.lines)
			}
		})
	}
}
