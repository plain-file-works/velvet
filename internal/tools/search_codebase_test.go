package tools

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Check search output against the reference results.
func TestSearchCodebaseReferenceResults(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte("before\n😀ПриветXYZ\nafter\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("requires ripgrep")
	}
	cases := []struct{ query, result string }{
		{"XYZ", "Found 1 result for pattern: XYZ\n\nsample.txt:2:17\n  3: after\n\n"},
		{"not-found", "No results found for pattern: not-found"},
	}
	if err := os.WriteFile(filepath.Join(dir, "flags.txt"), []byte("-needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cases = append(cases, struct{ query, result string }{"-needle", "Found 1 result for pattern: -needle\n\nflags.txt:1:1\n"})
	var queries []string
	for _, c := range cases {
		queries = append(queries, c.query)
	}
	queries = append(queries, "(?<=т)XYZ")
	args, err := json.Marshal(map[string][]string{"queries": queries})
	if err != nil {
		t.Fatal(err)
	}
	got := Execute(context.Background(), dir, "search_codebase", string(args))
	var results []operation
	if err = json.Unmarshal([]byte(got.Text), &results); err != nil {
		t.Fatal(got.Text)
	}
	if len(results) != len(queries) {
		t.Fatalf("got %d results for %d queries", len(results), len(queries))
	}
	if last := results[len(results)-1]; last.Success || last.Error == "" || last.Query != "(?<=т)XYZ" {
		t.Fatalf("unexpected fallback: %+v", last)
	}
	for i, c := range cases {
		if !results[i].Success || results[i].Query != c.query || results[i].Result != c.result {
			t.Errorf("query %q: got %+v, want %q", c.query, results[i], c.result)
		}
	}
}

// TestSearchOutputUTF16Limit checks the exact cutoff and the first truncated result using
// supplementary Unicode characters.
func TestSearchOutputUTF16Limit(t *testing.T) {
	half := strings.Repeat("😀", 12000)
	if got := capSearchOutput(half + half); got != half+half {
		t.Fatal("truncated at exact limit")
	}
	want := half + "\n[... search output truncated: 48001 chars total. Narrow the pattern or scope to view the elided matches ...]\n" + half
	if got := capSearchOutput(half + "x" + half); got != want {
		t.Fatal("incorrect UTF-16 window")
	}
}

// TestSearchFallbackUnavailable checks that a missing ripgrep executable is reported as a search
// failure.
func TestSearchFallbackUnavailable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, err := searchRG(context.Background(), t.TempDir(), "x")
	if err == nil {
		t.Fatal("missing ripgrep reported success")
	}
}
