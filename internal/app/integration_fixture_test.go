package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"velvet/internal/api"
)

// The large fixture must overflow this budget so compaction preserves the recent turns.
const integrationBudget = 14000

// liveWire is the subset of the final outbound JSON needed for assertions.
// It contains synthetic input in memory and is never printed or written to disk.
type liveWire struct {
	Model              string
	Tools              json.RawMessage
	Input              []json.RawMessage
	Store              *bool
	Stream             bool
	PreviousResponseID json.RawMessage `json:"previous_response_id"`
}

// liveTrace observes the production streaming client just before the socket.
// Requests use the original transport and a separate spending limit for each route.
type liveTrace struct {
	t        *testing.T
	next     http.RoundTripper
	endpoint string
	model    string
	budget   int
	wires    []liveWire
}

// RoundTrip checks the endpoint, model and stateless flags before sending a
// request. The headers and raw image bytes never leave the test's memory as logs.
func (trace *liveTrace) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.String() != trace.endpoint+"/responses" || req.Method != http.MethodPost {
		return nil, errors.New("integration request left the selected Responses endpoint")
	}
	if len(trace.wires) >= trace.budget {
		return nil, errors.New("integration request budget exhausted")
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var wire liveWire
	if err := json.NewDecoder(body).Decode(&wire); err != nil {
		return nil, err
	}
	if wire.Model != trace.model || wire.Store == nil || *wire.Store || !wire.Stream || len(wire.PreviousResponseID) != 0 {
		return nil, errors.New("integration request used an unexpected model or stateful request setting")
	}
	trace.wires = append(trace.wires, wire)
	// Report progress without recording the body or headers on disk.
	phase := "summary"
	if len(wire.Tools) > 0 {
		phase = "chat"
	}
	trace.t.Logf("request %d: %s with %d input items", len(trace.wires), phase, len(wire.Input))
	response, err := trace.next.RoundTrip(req)
	if response != nil && response.StatusCode != http.StatusOK {
		trace.t.Logf("request %d: HTTP %d", len(trace.wires), response.StatusCode)
	}
	return response, err
}

// liveRoute holds one resolved connection and the settings relevant to
// Responses. Its model can differ from the user's saved selection.
type liveRoute struct {
	connection
	profile connectionConfig
}

// observeLiveRoute installs a test-only transport around the unmodified
// production request path. This test runs serially because the client is shared.
func observeLiveRoute(t *testing.T, route liveRoute, budget int) *liveTrace {
	t.Helper()
	previous := streamClient
	next := previous.Transport
	// A route switch replaces the observer but keeps the underlying transport.
	// Chaining observers would send the second route through the first route's guard.
	if trace, ok := next.(*liveTrace); ok {
		next = trace.next
	}
	if next == nil {
		next = http.DefaultTransport
	}
	trace := &liveTrace{t: t, next: next, endpoint: route.endpoint, model: route.model, budget: budget}
	client := *previous
	client.Transport = trace
	streamClient = &client
	// Restore the client before the next provider's tests start.
	t.Cleanup(func() { streamClient = previous })
	return trace
}

// liveRequest uses the production request and compaction code against one
// archive. Each operation has a deadline even when the stream never completes.
func liveRequest(t *testing.T, route liveRoute, s *session, limit int, onDelta func(context.CancelFunc, streamDelta)) (api.Reply, error) {
	t.Helper()
	input, err := s.inputFor()
	liveCheck(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	state := requestContext{limit: limit, profile: route.profile, window: s.compactWindow(),
		systemPromptOverride: s.file.SystemPromptOverride(), conversationRules: s.file.ConversationRules(), saveCompaction: s.saveCompaction}
	// Pass deltas only to checks that need a real interruption or checkpoint.
	return respond(ctx, route.endpoint, route.key, route.model, s.projectDir(), input, func(delta streamDelta) {
		if onDelta != nil {
			onDelta(cancel, delta)
		}
	}, &state)
}

// liveCheck stops the current scenario at the first local fixture or archive error.
func liveCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// liveAnswer requires a completed provider response and only logs the error
// class on failure. Server error text can include credentials or opaque input.
func liveAnswer(t *testing.T, route liveRoute, s *session, limit int) api.Reply {
	t.Helper()
	response, err := liveRequest(t, route, s, limit, nil)
	if err != nil {
		var requestError *url.Error
		if errors.As(err, &requestError) {
			err = requestError.Err
		}
		detail := err.Error()
		if route.key != "" && strings.Contains(detail, route.key) {
			t.Fatal("provider error contained credentials")
		}
		// Keep only the local error envelope, before provider-supplied details.
		prefix, _, _ := strings.Cut(detail, ":")
		t.Fatalf("request failed: %s", prefix)
	}
	return response
}

// lastChat locates the normal request in one operation. Summary generation can
// issue several smaller requests or retry after hitting its output cap.
func lastChat(t *testing.T, wires []liveWire) liveWire {
	t.Helper()
	if len(wires) == 0 || len(wires[len(wires)-1].Tools) == 0 {
		t.Fatalf("expected a chat request after %d captured requests", len(wires))
	}
	return wires[len(wires)-1]
}

// equalLiveInput compares the serialized model input without printing its
// text, reasoning payloads or base64 images on failure.
func equalLiveInput(t *testing.T, actual, expected []json.RawMessage) {
	t.Helper()
	if !bytes.Equal(raw(actual), raw(expected)) {
		t.Fatalf("different input projection: got %d items, expected %d", len(actual), len(expected))
	}
}

// liveProjection rebuilds the equivalent next request without triggering
// another summarizer just to verify an unchanged, freshly reopened archive.
func liveProjection(t *testing.T, s *session) []json.RawMessage {
	t.Helper()
	input, err := s.inputFor()
	liveCheck(t, err)
	window := s.compactWindow()
	items, err := window.Prepare(t.Context(), nil, input, modelAdapter("responses", "", "").EstimateMessage, 128000, 0, false)
	liveCheck(t, err)
	return wireItems(t, items)
}

// liveRead reads a test archive snapshot before copying or checking its bytes.
func liveRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	liveCheck(t, err)
	return b
}

// liveOpen opens a fixture through the same loader and journal checks as the CLI.
func liveOpen(t *testing.T, path string) *session {
	t.Helper()
	s, err := openSession(path)
	liveCheck(t, err)
	// Deferred cleanup also releases an archive when a later assertion fails.
	t.Cleanup(func() { s.file.Close() })
	return s
}
