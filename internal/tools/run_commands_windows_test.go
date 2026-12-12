package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestWindowsCommandBatch verifies PowerShell source and direct argv in the normal batch path.
func TestWindowsCommandBatch(t *testing.T) {
	input := json.RawMessage(`{"commands":["'Привет \"Velvet\"' | Write-Output","[Console]::Error.WriteLine('problem'); exit 7",{"command":"cmd.exe","args":["/d","/c","exit","9"]}]}`)
	result, err := executeCommands(t.Context(), t.TempDir(), input)
	if err != nil {
		t.Fatal(err)
	}
	var ops []operation
	if err := json.Unmarshal([]byte(result.Text), &ops); err != nil {
		t.Fatal(err)
	}
	if len(ops) != 3 || !ops[0].Success || strings.TrimSpace(ops[0].Result) != `Привет "Velvet"` ||
		ops[1].Error != "Command exited with code 7" || !strings.Contains(ops[1].Result, "problem") ||
		ops[2].Error != "Command exited with code 9" {
		t.Fatal(result.Text)
	}
}

// TestWindowsCommandCancel checks that cancellation stops an actual child of PowerShell.
func TestWindowsCommandCancel(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const script = `$child=Start-Process powershell.exe -ArgumentList '-NoProfile -Command Start-Sleep -Seconds 60' -NoNewWindow -PassThru
[IO.File]::WriteAllText((Join-Path (Get-Location) 'child.pid'), [string]$child.Id)
$child.WaitForExit()`
	result := make(chan operation, 1)
	go func() { result <- executeCommand(ctx, dir, commandSpec{command: script}) }()
	var child windows.Handle
	for child == 0 {
		// PowerShell publishes its child's PID before waiting for that process.
		data, err := os.ReadFile(filepath.Join(dir, "child.pid"))
		if err == nil {
			if pid, err := strconv.ParseUint(string(data), 10, 32); err == nil {
				child, err = windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
				if err != nil {
					t.Fatal(err)
				}
				break
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case op := <-result:
			t.Fatalf("command exited before starting its child: %+v", op)
		case <-ctx.Done():
			t.Fatal("PowerShell did not start its child")
		case <-time.After(25 * time.Millisecond):
		}
	}
	// Clean up the process if cancellation leaves it alive.
	defer func() {
		windows.TerminateProcess(child, 1)
		windows.CloseHandle(child)
	}()
	cancel()
	if op := <-result; op.Success || !strings.Contains(op.Error, "context canceled") {
		t.Fatalf("command did not report cancellation: %+v", op)
	}
	if state, err := windows.WaitForSingleObject(child, 3000); err != nil || state != windows.WAIT_OBJECT_0 {
		t.Fatalf("child survived cancellation: %v, %v", state, err)
	}
}
