package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestEditorOperations exercises replacement and insertion against the same CRLF file.
func TestEditorOperations(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		args, content, detail string
		success               bool
	}{
		{`{"path":"sub/file","new_text":"a\r\nb\r\n"}`, "a\r\nb\r\n", "File created", true},
		{`{"path":"sub/file","old_text":"a\nb","new_text":"$&\nx"}`, "$&\r\nx\r\n", "-1: a", true},
		{`{"path":"sub/file","insert_line":"4","old_text":"ignored","new_text":"x"}`, "$&\r\nx\r\n\r\nx", "Inserted content at line 4", true},
		{`{"path":"sub/file","old_text":"x","new_text":""}`, "$&\r\nx\r\n\r\nx", "multiple occurrences", false},
		{`{"path":"sub/file","insert_line":6,"new_text":"x"}`, "$&\r\nx\r\n\r\nx", "range 1-5", false},
	} {
		result, err := runEditor(context.Background(), dir, json.RawMessage(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		var op operation
		if err := json.Unmarshal([]byte(result.Text), &op); err != nil || op.Success != tc.success || !strings.Contains(op.Result+op.Error, tc.detail) {
			t.Fatalf("%s: %s (%v)", tc.args, result.Text, err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "sub/file"))
		if err != nil || string(b) != tc.content {
			t.Fatalf("file contains %q (%v)", b, err)
		}
	}
}

// TestEditorLimits checks JavaScript length units and both ways of dividing the diff budget.
func TestEditorLimits(t *testing.T) {
	limit := strings.Repeat("😀", 3000)
	if editorSizeError("old_text", limit) != nil || editorSizeError("new_text", limit+"x") == nil {
		t.Fatal("incorrect UTF-16 size boundary")
	}
	for _, tc := range []struct {
		old, new int
		want     string
	}{{150, 150, "50 more removed, 50 more added"}, {10, 220, "0 more removed, 30 more added"}} {
		diff := editorDiff(strings.Repeat("a\n", tc.old), strings.Repeat("b\n", tc.new))
		if !strings.Contains(diff, tc.want) {
			t.Fatalf("unexpected truncation for %d/%d", tc.old, tc.new)
		}
	}
}
