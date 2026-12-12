package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"velvet/internal/api"

	"velvet/internal/acf"
)

// TestImageSurvivesCopyAndReplay checks that a copied archive supplies its own image bytes when
// the original chat is gone.
func TestImageSurvivesCopyAndReplay(t *testing.T) {
	var data bytes.Buffer
	if e := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 17, 11))); e != nil {
		t.Fatal(e)
	}
	a, e := newImage(data.Bytes())
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "original.acf.zip")
	s, e := openSession(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.userMessage("Describe it", []acf.Attachment{a}); e != nil {
		t.Fatal(e)
	}
	if e = s.file.Checkpoint("Hi"); e != nil {
		t.Fatal(e)
	}
	if e = s.message("assistant", "Hi", "example"); e != nil {
		t.Fatal(e)
	}
	s.file.Close()
	dest := filepath.Join(dir, "copy.acf.zip")
	b, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(dest, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e = os.Remove(src); e != nil {
		t.Fatal(e)
	}
	z, e := zip.OpenReader(dest)
	if e != nil {
		t.Fatal(e)
	}
	expected := map[string]bool{"conversation.jsonl": true, "meta/format_version": true, "resources/conversation/" + a.Info.ID + ".png": true}
	for _, f := range z.File {
		if !expected[f.Name] {
			t.Fatalf("unexpected ZIP member %s", f.Name)
		}
		delete(expected, f.Name)
	}
	if len(expected) != 0 {
		t.Fatalf("missing ZIP members: %v", expected)
	}
	z.Close()
	s, e = openSession(dest)
	if e != nil {
		t.Fatal(e)
	}
	// Close whichever archive handle the test currently owns, including after reopening.
	defer func() { s.file.Close() }()
	view := &ui{s: s, transcript: true, width: 162, height: 24, Lang: "en"}
	if !strings.Contains(view.View(), fmt.Sprintf("[Image: %s · 17×11 · %d bytes]", a.Info.Name, len(data.Bytes()))) {
		t.Fatal("missing image label")
	}
	if e = s.userMessage("What color?", nil); e != nil {
		t.Fatal(e)
	}
	input, e := s.inputFor()
	if e != nil {
		t.Fatal(e)
	}
	var m struct {
		Content []struct {
			Type, Text string
			URL        string `json:"image_url"`
		}
	}
	if e = json.Unmarshal(wireItems(t, input)[0], &m); e != nil {
		t.Fatal(e)
	}
	if len(input) != 3 || len(m.Content) != 2 || m.Content[0].Text != "Describe it" || m.Content[1].Type != "input_image" || m.Content[1].URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(data.Bytes()) {
		t.Fatal("incomplete multimodal replay")
	}
}

// TestToolImageReplay checks that an archived tool image still produces a linked function result
// after the source image is deleted.
func TestToolImageReplay(t *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "image.png")
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	chat := filepath.Join(dir, "chat.acf.zip")
	s, err := openSession(chat)
	if err != nil {
		t.Fatal(err)
	}
	item := api.ToolCall{ID: "image-call", Name: "read_files", Arguments: string(raw(obj{"files": []string{path}}))}
	a := api.Reply{Calls: []api.ToolCall{item}}
	calls, err := callsFrom(a.Calls)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.saveToolRound(a, calls, runTools(context.Background(), s.projectDir(), calls)); err != nil {
		t.Fatal(err)
	}
	s.file.Close()
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s, err = openSession(chat)
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	input, err := s.inputFor()
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Type   string
		CallID string `json:"call_id"`
		Output []struct {
			Type string
			URL  string `json:"image_url"`
		}
	}
	items := wireItems(t, input)
	if err = json.Unmarshal(items[len(items)-1], &result); err != nil {
		t.Fatal(err)
	}
	if result.Type != "function_call_output" || result.CallID != "image-call" || len(result.Output) != 2 || result.Output[1].Type != "input_image" || result.Output[1].URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString(data.Bytes()) {
		t.Fatal("image tool result did not survive replay")
	}
}
