package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestReadBatch verifies ordered, per-path results across failures, absolute paths, symlinks and
// normalized line bounds.
func TestReadBatch(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "data")
	if err := os.WriteFile(outside, []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"files": []any{"missing", outside, map[string]any{"start_line": "2"}, map[string]string{"filePath": "link"}}})
	got, err := runReadFiles(context.Background(), dir, args)
	if err != nil {
		t.Fatal(err)
	}
	var ops []operation
	if err = json.Unmarshal([]byte(got.Text), &ops); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 3 || ops[0].Success || ops[0].Error == "" || ops[1].Result != "2 | second" || ops[1].Query != outside+":2-EOF" || !ops[2].Success {
		t.Fatalf("%+v", ops)
	}
}

// TestReadWindow exercises newline handling and UTF-16, line-count and scan limits against
// representative windows.
func TestReadWindow(t *testing.T) {
	for _, tc := range []struct {
		input      string
		start, end int
		want       string
	}{
		{"a\rb\r\nc\nd", 2, 3, "2 | b\n3 | c"},
		{strings.Repeat("😀", 1001), 1, 1, strings.Repeat("😀", 1000) + " [line truncated]"},
		{strings.Repeat("x\n", 51000), 1, maxTextBytes, "Showing lines 1-2000 of 50000+ lines"},
		{strings.Repeat(strings.Repeat("x", 2000)+"\n", 24), 1, 24, "Showing lines 1-23 of 24"},
	} {
		got, err := readWindow(context.Background(), strings.NewReader(tc.input), tc.start, tc.end, tc.end == maxTextBytes)
		if err != nil || !strings.Contains(got, tc.want) {
			t.Fatalf("unexpected window (length %d), err=%v", len(got), err)
		}
	}
}
