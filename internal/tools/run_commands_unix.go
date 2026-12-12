//go:build !windows

package tools

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// shellCommand passes Unix shell source to Bash so it can interpret pipelines and redirections.
func shellCommand(ctx context.Context, source string) *exec.Cmd {
	return exec.CommandContext(ctx, "/bin/bash", "-c", source)
}

// configureCommandCancellation starts a process group and stops it on cancellation.
func configureCommandCancellation(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		// The group may already have exited when cancellation arrives.
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
