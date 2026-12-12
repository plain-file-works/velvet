package tools

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// shellCommand passes PowerShell source through UTF-8 stdin to avoid Windows
// command-line quoting, code page conversion, and command-line length limits.
func shellCommand(ctx context.Context, source string) *exec.Cmd {
	// The bootstrap keeps the submitted script intact and fails on PowerShell errors.
	const bootstrap = `[Console]::InputEncoding=[Text.UTF8Encoding]::new();` +
		`[Console]::OutputEncoding=[Text.UTF8Encoding]::new();` +
		`$ErrorActionPreference='Stop';$script=[Console]::In.ReadToEnd();` +
		`$script+=[Environment]::NewLine+'if(-not $?){exit 1}';` +
		`& ([ScriptBlock]::Create($script))`
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", bootstrap)
	cmd.Stdin = strings.NewReader(source)
	return cmd
}

// configureCommandCancellation hides child consoles and stops the command's
// process tree on cancellation, using the Cline executor's five-second watchdog.
func configureCommandCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	cmd.Cancel = func() error {
		var stopErr error
		// Pin the process handle so its PID cannot be reused during taskkill.
		err := cmd.Process.WithHandle(func(uintptr) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			kill := exec.CommandContext(ctx, "taskkill.exe", "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
			kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			// If taskkill fails, stop the original process through its own handle.
			if kill.Run() != nil {
				stopErr = cmd.Process.Kill()
			}
		})
		if err != nil {
			return err
		}
		return stopErr
	}
}
