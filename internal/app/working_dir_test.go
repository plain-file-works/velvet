package app

import (
	"archive/zip"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"velvet/internal/api"
)

// A normal tool round leaves the archive default implicit. Only the settings
// action writes the override, which follows the archive when both folders move.
func TestWorkingDirMovesWithArchive(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	layout := filepath.Join(root, "layout")
	project := filepath.Join(layout, "project files")
	if err := os.MkdirAll(project, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(layout, "sample.acf.zip")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	// Close the active archive handle, which can change after moving and reopening the fixture.
	defer func() { s.file.Close() }()
	// read runs a file tool against the session's resolved working directory and verifies the selected fixture.
	read := func(want string) {
		t.Helper()
		call := api.ToolCall{ID: "read", Name: "read_files", Arguments: `{"files":[{"path":"note.txt"}]}`}
		calls, err := callsFrom([]api.ToolCall{call})
		if err != nil {
			t.Fatal(err)
		}
		results := runTools(context.Background(), s.workingDir(), calls)
		if !strings.Contains(results[0].Text, want) {
			t.Fatal(results)
		}
		if err = s.saveToolRound(api.Reply{Calls: []api.ToolCall{call}}, calls, results); err != nil {
			t.Fatal(err)
		}
	}
	// stored checks whether an explicit working directory is present in the archive.
	stored := func(want string) {
		t.Helper()
		z, err := zip.OpenReader(s.path)
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		b, err := fs.ReadFile(&z.Reader, "meta/working_dir")
		if want == "" && !errors.Is(err, fs.ErrNotExist) || want != "" && (err != nil || string(b) != want) {
			t.Fatalf("entry = %q, %v", b, err)
		}
	}
	for dir, value := range map[string]string{project: "selected folder", layout: "archive folder"} {
		if err = os.WriteFile(filepath.Join(dir, "note.txt"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	label, detail := s.workingDirLabel("")
	if label != "not set" || detail != "chat folder: ~/layout" {
		t.Fatalf("unexpected default label %q %q", label, detail)
	}
	read("archive folder")
	stored("")
	if err = s.setWorkingDir("~/layout/project files"); err != nil {
		t.Fatal(err)
	}
	if err = s.setWorkingDir("missing"); err == nil {
		t.Fatal("missing folder accepted")
	}
	label, detail = s.workingDirLabel("")
	if label != "~/layout/project files" || detail != "" {
		t.Fatalf("unexpected explicit label %q %q", label, detail)
	}
	read("selected folder")
	stored("project files")
	if err = s.file.Close(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, "moved")
	if err = os.Rename(layout, moved); err != nil {
		t.Fatal(err)
	}
	reopened, err := openSession(filepath.Join(moved, filepath.Base(path)))
	if err != nil {
		t.Fatal(err)
	}
	s = reopened
	if got := homePath(s.workingDir()); got != "~/moved/project files" {
		t.Fatal(got)
	}
	read("selected folder")
	if err = s.setWorkingDir("."); err != nil {
		t.Fatal(err)
	}
	stored("")
}

// TestWorkingDirectoryNotice verifies that only submitting a prompt consumes a move.
func TestWorkingDirectoryNotice(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	path := filepath.Join(a, "chat.acf.zip")
	// submit reopens the file each time to exercise persisted state, not just memory.
	submit := func(text string) {
		t.Helper()
		s, err := openSession(path)
		if err != nil {
			t.Fatal(err)
		}
		defer s.file.Close()
		if err = s.userMessage(text, nil); err != nil {
			t.Fatal(err)
		}
	}
	submit("first")
	moved := filepath.Join(b, "chat.acf.zip")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(moved, data, 0600); err != nil {
		t.Fatal(err)
	}
	path = moved
	submit("second")
	submit("third")
	s, err := openSession(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.file.Close()
	if s.file.WorkingDir() != "" || s.file.LastWorkingDir() != b {
		t.Fatal("last directory must not pin the project")
	}
	want := []string{"first", "[Environment] Working directory changed from " + a + " to " + b + ".", "second", "third"}
	if len(s.turns) != len(want) {
		t.Fatal(s.turns)
	}
	for i, msg := range s.turns {
		if msg.Role != "user" || msg.Content != want[i] {
			t.Fatalf("message %d: %+v", i, msg)
		}
	}
}
