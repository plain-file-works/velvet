//go:build !windows

package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestCommandBatch checks independent results for shell syntax, direct argv, a failed command and
// a split heredoc.
func TestCommandBatch(t *testing.T) {
	raw := json.RawMessage(`{"commands":["printf 'a\\n'","printf problem >&2; exit 7",{"command":"printf","args":["%s","$HOME"]},"cat <<'END'","hello","END"]}`)
	result, err := executeCommands(context.Background(), t.TempDir(), raw)
	if err != nil {
		t.Fatal(err)
	}
	var ops []operation
	if err = json.Unmarshal([]byte(result.Text), &ops); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 4 || ops[0].Result != "a\n" || ops[1].Success || !strings.Contains(ops[1].Result, "problem") || ops[1].Error != "Command exited with code 7" || ops[2].Result != "$HOME" || ops[3].Result != "hello\n" {
		t.Fatal(result.Text)
	}
}

// TestCommandCancel checks that cancellation terminates a shell and its waiting child promptly.
func TestCommandCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)
	before := time.Now()
	op := executeCommand(ctx, t.TempDir(), commandSpec{command: "sleep 20 & wait"})
	if op.Success || time.Since(before) > 3*time.Second {
		t.Fatal(op)
	}
}

// TestOutputWindow checks that long command output retains its first and last characters and the
// original length.
func TestOutputWindow(t *testing.T) {
	op := executeCommand(context.Background(), t.TempDir(), commandSpec{command: "printf START; head -c 60000 /dev/zero | tr '\\0' x; printf END"})
	if !op.Success || !strings.HasPrefix(op.Result, "START") || !strings.HasSuffix(op.Result, "END") || !strings.Contains(op.Result, "60008 chars total") || len(op.Result) > 48500 {
		t.Fatal("incorrect output window")
	}
}
