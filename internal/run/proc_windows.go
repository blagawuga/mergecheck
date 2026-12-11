//go:build windows

package run

import (
	"context"
	"os/exec"
)

// shellCommand builds the command that runs a repo's test string. On Windows the
// test command is handed to cmd.exe.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd", "/C", command)
}

// startProc is a no-op on Windows; there is no process-group concept to set up.
func startProc(cmd *exec.Cmd) {}

// killProc terminates the child process.
func killProc(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
