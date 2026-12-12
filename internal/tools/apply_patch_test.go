package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPatchLifecycle covers both input formats, multiple files, CRLF and a legacy shell wrapper.
func TestPatchLifecycle(t *testing.T) {
	dir := t.TempDir()
	// run applies a fixture patch to the temporary worktree and returns its report.
	run := func(s string) string {
		t.Helper()
		v, err := executePatch(context.Background(), dir, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	run("%%bash\napply_patch <<EOF\n*** Begin Patch\n*** Add File: old\n+hello\n*** Add File: remove\n+x\n*** End Patch  \nEOF")
	if err := os.WriteFile(filepath.Join(dir, "old"), []byte("hello\r\nworld\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	msg := run("*** Update File: old\n*** Move to: sub/new\n@@ hello\n-world\n+earth\n*** Delete File: remove")
	if msg != "Successfully applied patch to the following files:\nold -> sub/new\nremove: [deleted]" {
		t.Fatal(msg)
	}
	b, err := os.ReadFile(filepath.Join(dir, "sub/new"))
	if err != nil || string(b) != "hello\r\nearth\r\n" {
		t.Fatalf("%q: %v", b, err)
	}
	for _, name := range []string{"old", "remove"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal(name, err)
		}
	}
}

// TestPatchMatching checks the SDK's penalties, canonical equivalence and EOF fallback.
func TestPatchMatching(t *testing.T) {
	for _, tc := range []struct {
		source, old string
		eof         bool
		fuzz        int
	}{
		{"line ", "line", false, 1}, {" line", "line", false, 100}, {"abcdef", "abcxef", false, 1000}, {"x\ny", "x", true, 10000}, {"“e\u0301”", "\"é\"", false, 0},
	} {
		idx, f, _, err := matchPatch(context.Background(), strings.Split(tc.source, "\n"), []string{tc.old}, 0, tc.eof)
		if err != nil || idx != 0 || f != tc.fuzz {
			t.Errorf("%q: idx=%d fuzz=%d err=%v", tc.source, idx, f, err)
		}
	}
}

// TestPatchFailureBeforeWrite checks that parse errors reject even earlier valid operations.
func TestPatchFailureBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "original")
	if err := os.WriteFile(path, []byte("stable"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ patch, msg string }{
		{"*** Add File: fresh\n+new\n*** Update File: original\n@@\n-xyz\n+y", "1 hunk did not match"},
		{"*** Add File: original\n+x", "File already exists"},
		{"*** Begin Patch\n*** Delete File: original", "incomplete sentinels"},
		{"*** Add File: ../outside\n+x", "Path must stay within cwd"},
		{"*** Update File: original\n\n*** End Patch", "incomplete sentinels"},
		{"*** Update File: original\n\n@@", "Invalid Line"},
	} {
		_, err := executePatch(context.Background(), dir, tc.patch)
		if err == nil || !strings.Contains(err.Error(), tc.msg) {
			t.Fatalf("%q: %v", tc.patch, err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || string(b) != "stable" {
		t.Fatal(string(b), err)
	}
	if _, err = os.Stat(filepath.Join(dir, "fresh")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
