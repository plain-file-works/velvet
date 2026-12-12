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
func TestProjectDirMovesWithArchive(t *testing.T) {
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
	// read runs a file tool against the session's resolved project directory and verifies the selected fixture.
	read := func(want string) {
		t.Helper()
		call := api.ToolCall{ID: "read", Name: "read_files", Arguments: `{"files":[{"path":"note.txt"}]}`}
		calls, err := callsFrom([]api.ToolCall{call})
		if err != nil {
			t.Fatal(err)
		}
		results := runTools(context.Background(), s.projectDir(), calls)
		if !strings.Contains(results[0].Text, want) {
			t.Fatal(results)
		}
		if err = s.saveToolRound(api.Reply{Calls: []api.ToolCall{call}}, calls, results); err != nil {
			t.Fatal(err)
		}
	}
	// stored checks whether an explicit project directory is present in the archive.
	stored := func(want string) {
		t.Helper()
		z, err := zip.OpenReader(s.path)
		if err != nil {
			t.Fatal(err)
		}
		defer z.Close()
		b, err := fs.ReadFile(&z.Reader, "meta/project_dir")
		if want == "" && !errors.Is(err, fs.ErrNotExist) || want != "" && (err != nil || string(b) != want) {
			t.Fatalf("entry = %q, %v", b, err)
		}
	}
	for dir, value := range map[string]string{project: "selected folder", layout: "archive folder"} {
		if err = os.WriteFile(filepath.Join(dir, "note.txt"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	label, detail := s.projectDirLabel("")
	if label != "not set" || detail != "chat folder: ~/layout" {
		t.Fatalf("unexpected default label %q %q", label, detail)
	}
	read("archive folder")
	stored("")
	if err = s.setProjectDir("~/layout/project files"); err != nil {
		t.Fatal(err)
	}
	if err = s.setProjectDir("missing"); err == nil {
		t.Fatal("missing folder accepted")
	}
	label, detail = s.projectDirLabel("")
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
	if got := homePath(s.projectDir()); got != "~/moved/project files" {
		t.Fatal(got)
	}
	read("selected folder")
	if err = s.setProjectDir("."); err != nil {
		t.Fatal(err)
	}
	stored("")
}
