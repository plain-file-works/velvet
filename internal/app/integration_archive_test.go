package app

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"velvet/internal/api"

	"velvet/internal/acf"
)

const (
	oldImageTurn   = "INTEGRATION-OLD-IMAGE"
	freshImageTurn = "INTEGRATION-FRESH-IMAGE"
	firstLogTurn   = "INTEGRATION-FIRST-LOG"
	secondLogTurn  = "INTEGRATION-SECOND-LOG"
	oldLogTail     = "INTEGRATION-RAW-TOOL-ROW"
	deletedTurn    = "INTEGRATION-DELETED-TURN"
	coveredThought = "INTEGRATION-OPAQUE-REASONING"
)

// liveImage creates a small valid PNG with a distinct digest. No private data
// or clipboard state is needed to exercise the upload and replay paths.
func liveImage(t *testing.T, shade color.RGBA) acf.Attachment {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			img.SetRGBA(x, y, shade)
		}
	}
	var data bytes.Buffer
	liveCheck(t, png.Encode(&data, img))
	attachment, err := newImage(data.Bytes())
	liveCheck(t, err)
	return attachment
}

// seedLiveLog executes a real file read in the fixture directory. Its capped
// output is longer than the residual context budget, so the cut cannot retain
// the batch even if the surrounding short answers vary by model.
func seedLiveLog(t *testing.T, s *session, marker string) {
	t.Helper()
	const name = "build.log"
	lines := marker + "\n" + strings.Repeat(oldLogTail+" — synthetic build output for the integration test.\n", 660)
	liveCheck(t, os.WriteFile(filepath.Join(s.projectDir(), name), []byte(lines), 0600))
	liveCheck(t, s.userMessage("Read the build log for "+marker+".", nil))
	calls := []acf.ToolCall{{ID: "call_" + acf.NewID(), Function: acf.Function{
		Name: "read_files", Arguments: string(raw(obj{"files": []obj{{"path": name}}})),
	}}}
	results := runTools(t.Context(), s.projectDir(), calls)
	if len(results[0].Text) < integrationBudget*3 {
		t.Fatal("the tool fixture is too small to force it across the cut")
	}
	// This fixture reasoning is intentionally covered. An ordinary provider
	// request should only ever see actual reasoning that provider generated.
	a := api.Reply{Reasoning: []json.RawMessage{raw(obj{
		"type": "reasoning", "encrypted_content": coveredThought,
	})}}
	liveCheck(t, s.saveToolRound(a, calls, results))
	liveCheck(t, s.message("assistant", "Build log recorded.", ""))
}

// checkLiveArchive sends copies of the same seeded chat through both retention
// modes. The pruning branch then exercises another cut and a manual ACF edit.
func checkLiveArchive(t *testing.T, route liveRoute, trace *liveTrace) {
	dir := t.TempDir()
	original := liveOpen(t, filepath.Join(dir, "original.acf.zip"))
	old := liveImage(t, color.RGBA{R: 240, A: 255})
	second := liveImage(t, color.RGBA{G: 240, A: 255})
	fresh := liveImage(t, color.RGBA{B: 240, A: 255})
	liveCheck(t, original.userMessage(oldImageTurn+" (old attachment).", []acf.Attachment{old}))
	liveCheck(t, original.message("assistant", "Earlier attachment recorded.", ""))
	seedLiveLog(t, original, firstLogTurn)
	liveCheck(t, original.userMessage(freshImageTurn+" shows two new images. Reply with a short acknowledgement.",
		[]acf.Attachment{second, fresh}))
	liveCheck(t, original.file.Close())
	snapshot := liveRead(t, original.path)
	for _, branch := range []struct {
		name string
		keep bool
	}{{"prune", false}, {"keep", true}} {
		t.Run(branch.name, func(t *testing.T) {
			path := filepath.Join(dir, branch.name+".acf.zip")
			liveCheck(t, os.WriteFile(path, snapshot, 0600))
			s := liveOpen(t, path)
			liveCheck(t, s.file.SetKeepFullHistory(branch.keep))
			start := len(trace.wires)
			response := liveAnswer(t, route, s, integrationBudget)
			wires := trace.wires[start:]
			first := lastChat(t, wires)
			checkLiveSummary(t, wires, oldImageTurn, firstLogTurn, "[image:image/png]", "[Bot tool calls]: read_files",
				"[Tool result]:", "...[truncated ", "[Bot thinking]: [redacted]")
			if bytes.Contains(raw(wires[:len(wires)-1]), []byte(freshImageTurn)) {
				t.Fatal("the latest user turn was sent to the first summarizer")
			}
			checkLiveChat(t, first, freshImageTurn, second, fresh)
			// The old tool exchange and images may be described in the summary;
			// its original items must not accompany the synthetic user message.
			for _, item := range first.Input[1:] {
				if bytes.Contains(item, []byte(oldImageTurn)) || bytes.Contains(item, []byte(oldLogTail)) {
					t.Fatal("covered items were sent alongside the first summary")
				}
			}
			checkLiveRetention(t, s, branch.keep, old, second, fresh)
			liveCheck(t, s.file.Close())
			s = liveOpen(t, path)
			equalLiveInput(t, liveProjection(t, s), first.Input)
			liveCheck(t, s.assistantMessage(response))
			if !branch.keep {
				checkLiveSecondCut(t, route, trace, s)
			}
		})
	}
	if !bytes.Equal(liveRead(t, original.path), snapshot) {
		t.Fatal("continuing the copies changed the original ACF")
	}
}

// checkLiveSummary verifies that older material reached a summary request
// before the normal model call. The summarizer gets placeholders for images.
func checkLiveSummary(t *testing.T, wires []liveWire, markers ...string) {
	t.Helper()
	if len(wires) < 2 {
		t.Fatal("expected a summary before the chat request")
	}
	var transcript strings.Builder
	for _, wire := range wires[:len(wires)-1] {
		if len(wire.Tools) != 0 || len(wire.Input) != 1 {
			t.Fatal("summary did not use its own single-message request")
		}
		var prompt struct{ Role, Content string }
		liveCheck(t, json.Unmarshal(wire.Input[0], &prompt))
		if prompt.Role != "user" || strings.Contains(prompt.Content, "data:image/") ||
			strings.Contains(prompt.Content, coveredThought) {
			t.Fatal("summary input carried a raw attachment, reasoning payload or unexpected role")
		}
		transcript.WriteString(prompt.Content)
	}
	for i, marker := range markers {
		if !strings.Contains(transcript.String(), marker) {
			t.Fatalf("summary request omitted fixture marker %d", i+1)
		}
	}
}

// checkLiveChat checks the handoff role, verbatim recent prompt, and the
// exact decoded image digests in the input sent to the provider.
func checkLiveChat(t *testing.T, wire liveWire, latest string, images ...acf.Attachment) {
	t.Helper()
	if len(wire.Input) < 2 {
		t.Fatal("request omitted the handoff or the recent tail")
	}
	var handoff struct{ Role, Content string }
	liveCheck(t, json.Unmarshal(wire.Input[0], &handoff))
	if handoff.Role != "user" || !strings.HasPrefix(handoff.Content, "Context summary:\n\n") {
		t.Fatal("normal request did not start with a synthetic user handoff")
	}
	if !bytes.Contains(wire.Input[len(wire.Input)-1], []byte(latest)) {
		t.Fatal("normal request omitted the latest user prompt")
	}
	var hashes [][32]byte
	for _, item := range wire.Input[1:] {
		var entry struct {
			Type            string
			Content, Output json.RawMessage
		}
		liveCheck(t, json.Unmarshal(item, &entry))
		if entry.Type == "function_call" || entry.Type == "function_call_output" || bytes.Contains(item, []byte(coveredThought)) {
			t.Fatal("covered tool exchange or reasoning remained in the recent tail")
		}
		for _, value := range []json.RawMessage{entry.Content, entry.Output} {
			if len(value) == 0 || value[0] != '[' {
				continue
			}
			var parts []struct {
				Type string
				URL  string `json:"image_url"`
			}
			liveCheck(t, json.Unmarshal(value, &parts))
			for _, part := range parts {
				if part.Type != "input_image" {
					continue
				}
				base64Text, ok := strings.CutPrefix(part.URL, "data:image/png;base64,")
				if !ok {
					t.Fatal("expected a PNG data URL for the retained attachment")
				}
				b, err := base64.StdEncoding.DecodeString(base64Text)
				liveCheck(t, err)
				hashes = append(hashes, sha256.Sum256(b))
			}
		}
	}
	if len(hashes) != len(images) {
		t.Fatalf("sent %d images, expected %d", len(hashes), len(images))
	}
	for i, img := range images {
		if hashes[i] != sha256.Sum256(img.Data) {
			t.Fatal("an outbound image changed or appeared in the wrong order")
		}
	}
	if len(hashes) > 0 {
		t.Logf("retained PNG SHA-256: %x", hashes)
	}
}

// checkLiveRetention checks both the JSONL and the physical ZIP members so a
// dangling resource or a hidden copy of a deleted attachment fails the test.
func checkLiveRetention(t *testing.T, s *session, keep bool, old, second, fresh acf.Attachment) {
	t.Helper()
	journal := savedJournal(t, s.path)
	if s.summary == nil || s.summary.Covered != 0 ||
		!strings.Contains(strings.SplitN(journal, "\n", 2)[0], `"covered":0`) {
		t.Fatal("the active journal must start with a summary")
	}
	// A generated summary may quote the fixture text. Inspect original
	// messages and resource declarations independently of that wording.
	for line := range strings.SplitSeq(strings.TrimSuffix(journal, "\n"), "\n") {
		if strings.Contains(line, `"type":"message"`) && strings.Contains(line, oldLogTail) ||
			strings.Contains(line, `"type":"resource"`) && strings.Contains(line, old.Info.ID) {
			t.Fatal("archived tool output or resource declaration remained active")
		}
	}
	z, err := zip.OpenReader(s.path)
	liveCheck(t, err)
	defer z.Close()
	history, err := fs.ReadFile(&z.Reader, "archive.jsonl")
	if keep {
		liveCheck(t, err)
		if !bytes.Contains(history, []byte(oldLogTail)) || !bytes.Contains(history, []byte(old.Info.ID)) ||
			bytes.Contains(history, []byte(fresh.Info.ID)) || bytes.Contains(history, []byte(second.Info.ID)) {
			t.Fatal("archive must contain the covered tool output and resources")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pruning should leave no archive.jsonl: %v", err)
	}
	// The active path disappears once its image leaves conversation.jsonl.
	if _, err := fs.ReadFile(&z.Reader, "resources/conversation/"+old.Info.ID+".png"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("compaction left the active attachment ZIP member: %v", err)
	}
	archivedPath := "resources/archive/" + old.Info.ID + ".png"
	if keep {
		archived := s.resources[old.Info.ID]
		data, err := s.file.ReadImage(archived)
		liveCheck(t, err)
		if !bytes.Equal(data, old.Data) {
			t.Fatal("archived image changed")
		}
	} else if _, err := fs.ReadFile(&z.Reader, archivedPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("pruning left an archived attachment ZIP member: %v", err)
	}
	for _, retained := range []acf.Attachment{second, fresh} {
		data, err := s.file.ReadImage(retained.Info)
		liveCheck(t, err)
		if sha256.Sum256(data) != sha256.Sum256(retained.Data) {
			t.Fatal("retained attachment changed in ACF")
		}
	}
}

// checkLiveSecondCut checks the preceding summary as input to the second cut,
// then edits an expendable turn out of the closed pruned archive.
func checkLiveSecondCut(t *testing.T, route liveRoute, trace *liveTrace, s *session) {
	t.Helper()
	var previous struct{ Content string }
	liveCheck(t, json.Unmarshal(s.summary.Message, &previous))
	seedLiveLog(t, s, secondLogTurn)
	liveCheck(t, s.userMessage("INTEGRATION-LATEST: acknowledge the second build briefly.", nil))
	start := len(trace.wires)
	response := liveAnswer(t, route, s, integrationBudget)
	wires := trace.wires[start:]
	checkLiveSummary(t, wires, freshImageTurn, secondLogTurn,
		"Previous summary:\n"+strings.TrimPrefix(previous.Content, "Context summary:\n\n"))
	checkLiveChat(t, lastChat(t, wires), "INTEGRATION-LATEST")
	if s.summary == nil || s.summary.Covered != 0 {
		t.Fatal("a second pruned archive must retain only the newest handoff")
	}
	liveCheck(t, s.assistantMessage(response))
	liveCheck(t, s.userMessage(deletedTurn+" request.", nil))
	liveCheck(t, s.message("assistant", deletedTurn+" reply.", ""))
	liveCheck(t, s.file.Close())
	deleteFixtureTurn(t, s.path)
	s = liveOpen(t, s.path)
	liveCheck(t, s.userMessage("Acknowledge this continuation in one short sentence.", nil))
	start = len(trace.wires)
	liveAnswer(t, route, s, integrationBudget)
	input := lastChat(t, trace.wires[start:]).Input
	if bytes.Contains(raw(input), []byte(deletedTurn)) {
		t.Fatal("the manually deleted turn reached the model")
	}
	equalLiveInput(t, input, liveProjection(t, s))
}

// deleteFixtureTurn repacks the closed test archive with just its expendable
// two text records removed, preserving every other member as a ZIP editor would.
func deleteFixtureTurn(t *testing.T, path string) {
	t.Helper()
	source, err := zip.OpenReader(path)
	liveCheck(t, err)
	defer source.Close()
	var buffer bytes.Buffer
	target := zip.NewWriter(&buffer)
	removed := 0
	for _, member := range source.File {
		if member.Name != "conversation.jsonl" {
			liveCheck(t, target.Copy(member))
			continue
		}
		in, err := member.Open()
		liveCheck(t, err)
		data, err := io.ReadAll(in)
		liveCheck(t, in.Close())
		liveCheck(t, err)
		part, err := target.Create(member.Name)
		liveCheck(t, err)
		for line := range bytes.SplitAfterSeq(data, []byte{'\n'}) {
			if bytes.Contains(line, []byte(deletedTurn)) && bytes.Contains(line, []byte(`"type":"message"`)) {
				removed++
				continue
			}
			_, err := part.Write(line)
			liveCheck(t, err)
		}
	}
	liveCheck(t, target.Close())
	liveCheck(t, source.Close())
	if removed != 2 {
		t.Fatalf("edited %d records, expected one complete exchange", removed)
	}
	liveCheck(t, os.WriteFile(path, buffer.Bytes(), 0600))
}

// readsFixture allows the single-file shapes used by the real provider and
// checks the resolved path before dispatching the model-supplied arguments.
func readsFixture(arguments, dir string) bool {
	// Match exact JSON keys, as the production reader does. A case-folded
	// struct decoder could validate a different field from the one it uses.
	body := json.RawMessage(arguments)
	var args map[string]json.RawMessage
	if json.Unmarshal(body, &args) != nil {
		return false
	}
	for _, key := range []string{"files", "file_paths", "paths"} {
		if field, ok := args[key]; ok {
			body = field
			break
		}
	}
	var files []json.RawMessage
	if json.Unmarshal(body, &files) != nil {
		files = []json.RawMessage{body}
	}
	if len(files) != 1 {
		return false
	}
	var file string
	if json.Unmarshal(files[0], &file) != nil {
		var entry map[string]json.RawMessage
		if json.Unmarshal(files[0], &entry) != nil {
			return false
		}
		for _, key := range []string{"path", "file_path", "filePath"} {
			// A nil string distinguishes JSON null from an actual path.
			var value *string
			if json.Unmarshal(entry[key], &value) == nil && value != nil {
				file = *value
				break
			}
		}
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(dir, file)
	}
	return filepath.Clean(file) == filepath.Join(dir, "lookup.txt")
}

// TestIntegrationReadGuard ensures the live tool probe cannot dispatch a read
// outside its fixture even when model-supplied JSON has lookalike field names.
func TestIntegrationReadGuard(t *testing.T) {
	dir := t.TempDir()
	for _, example := range []struct {
		args string
		want bool
	}{
		{`{"files":[{"path":"./lookup.txt"}]}`, true},
		{`{"files":["lookup.txt"]}`, true},
		{`{"file_paths":[{"filePath":"lookup.txt"}]}`, true},
		{`{"path":"lookup.txt"}`, true},
		{string(raw(obj{"files": []string{filepath.Join(dir, "lookup.txt")}})), true},
		{`{"files":["lookup.txt","other.txt"]}`, false},
		{`{"files":["../lookup.txt"]}`, false},
		{`{"Files":["lookup.txt"],"path":"/other.txt"}`, false},
		{`{"files":[{"Path":"lookup.txt","file_path":"/other.txt"}]}`, false},
	} {
		if got := readsFixture(example.args, dir); got != example.want {
			t.Fatalf("fixture guard returned %t, expected %t", got, example.want)
		}
	}
}

// fixtureReply is the offline transport for validating the long archive fixture
// without a socket, credentials or a paid request.
type fixtureReply struct{}

// RoundTrip produces one completed SSE response valid for both a short summary
// and a short chat reply. The surrounding observer checks the actual requests.
func (fixtureReply) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Body.Close()
	recorder := httptest.NewRecorder()
	completeCompactionResponse(recorder, "Fixture handoff.", 0)
	return recorder.Result(), nil
}

// TestIntegrationFixture validates archive preparation, both cuts, the edit
// and switching the observer without opening any network sockets.
func TestIntegrationFixture(t *testing.T) {
	previous := streamClient
	// Restore in reverse order after observeLiveRoute restores the stub client.
	t.Cleanup(func() { streamClient = previous })
	streamClient = &http.Client{Transport: fixtureReply{}}
	route := liveRoute{connection{endpoint: "http://fixture.invalid/v1", model: "fixture"},
		connectionConfig{Type: "responses"}}
	checkLiveArchive(t, route, observeLiveRoute(t, route, 12))
	// A second observer must forward to the underlying transport without
	// applying the first observer's endpoint or model restrictions.
	s := liveOpen(t, filepath.Join(t.TempDir(), "fixture-switch.acf.zip"))
	liveCheck(t, s.userMessage("Check the second route.", nil))
	route.connection = connection{endpoint: "http://second.invalid/v1", model: "second"}
	trace := observeLiveRoute(t, route, 1)
	liveAnswer(t, route, s, integrationBudget)
	lastChat(t, trace.wires)
}
