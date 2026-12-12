package app

import (
	"archive/zip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"velvet/internal/acf"
	"velvet/internal/api"
	"velvet/internal/compaction"
)

// TestDeferredHistory exercises startup, ordinary saves and compaction while
// a snapshot is still pending on the UI loop.
func TestDeferredHistory(t *testing.T) {
	fixturePath := filepath.Join(t.TempDir(), "fixture.acf.zip")
	// check reports the operation that failed before the test uses its result.
	check := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// checkpoint summarizes one active message and leaves the following turn intact.
	checkpoint := func(content string) compaction.Checkpoint {
		return compaction.Checkpoint{Covered: 1, Replacement: []api.Message{compaction.Summary(content)}}
	}
	s, err := openSession(fixturePath)
	check(t, err)
	check(t, s.file.SetKeepFullHistory(true))
	image := acf.NewImage("image/png", 3)
	archivedImage := "resources/archive/" + image.ID + ".png"
	check(t, s.userMessage("archived prompt", []acf.Attachment{{Info: image, Data: []byte("img")}}))
	check(t, s.message("user", "first active prompt", ""))
	_, err = s.saveCompaction(checkpoint("initial summary"))
	check(t, err)
	check(t, s.file.Close())
	fixture, err := os.ReadFile(fixturePath)
	check(t, err)

	for _, scenario := range []string{"save", "compact", "prune"} {
		t.Run(scenario, func(t *testing.T) {
			copyPath := filepath.Join(t.TempDir(), "copy.acf.zip")
			check(t, os.WriteFile(copyPath, fixture, 0600))
			s, err := openSession(copyPath)
			check(t, err)
			defer s.file.Close()
			m := &ui{s: s, width: 102, height: 28}
			if !s.file.HistoryPending() || len(s.turns) != 1 || len(s.lines) != 2 || s.lines[0].Pruned {
				t.Fatal("initial load should display the active conversation and its summary")
			}
			if strings.Contains(m.View(), "archived prompt") {
				t.Fatal("initial display already contains archived history")
			}
			if cmd := m.Init(); cmd == nil {
				t.Fatal("chat startup did not begin the archive load")
			}
			// A fresh chat screen after visiting settings can still receive the
			// same background result. Hold it until after an ordinary ZIP replacement.
			resumed := m.Init()
			if resumed == nil {
				t.Fatal("archive result is unavailable after returning from settings")
			}
			check(t, s.message("user", "new active prompt", ""))
			active := 2
			if scenario != "save" {
				if scenario == "prune" {
					check(t, s.file.SetKeepFullHistory(false))
				}
				saved := make(chan compactionSave, 1)
				m.Update(chunk{compaction: &compactionResult{checkpoint("new summary"), saved}})
				check(t, (<-saved).err)
				active = 1
			}
			m.Update(resumed())
			if m.status != "" || s.file.HistoryPending() {
				t.Fatalf("history load did not finish: %q", m.status)
			}
			view := m.View()
			if !strings.Contains(view, "new active prompt") ||
				strings.Contains(view, "archived prompt") != (scenario != "prune") ||
				len(s.turns) != active {
				t.Fatalf("wrong history or context after %s:\n%s", scenario, view)
			}
			if scenario != "save" && (!strings.Contains(string(s.summary.Message), "new summary") ||
				strings.Contains(view, "first active prompt") != (scenario == "compact")) {
				t.Fatal("an old background result replaced the newer compaction")
			}
			z, err := zip.OpenReader(copyPath)
			check(t, err)
			defer z.Close()
			body, err := fs.ReadFile(&z.Reader, "archive.jsonl")
			if scenario == "prune" {
				if !os.IsNotExist(err) {
					t.Fatalf("pruning left an archived journal: %v", err)
				}
				if _, err := fs.ReadFile(&z.Reader, archivedImage); !os.IsNotExist(err) {
					t.Fatalf("pruning left an archived resource: %v", err)
				}
				return
			}
			check(t, err)
			if !strings.Contains(string(body), "archived prompt") || !strings.Contains(string(body), image.ID) ||
				strings.Contains(string(body), "first active prompt") != (scenario == "compact") {
				t.Fatal("persisted history disagrees with the displayed archive")
			}
			icon, err := fs.ReadFile(&z.Reader, archivedImage)
			check(t, err)
			if string(icon) != "img" {
				t.Fatal("preserving the archived journal changed its attachment")
			}
		})
	}
}
