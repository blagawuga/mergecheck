//go:build unix

package run

import (
	"context"
	"os/exec"
	"syscall"
)

// shellCommand builds the command that runs a repo's test string. On Unix the
// test command is a shell line, exactly as a developer would type it.
func shellCommand(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", command)
}

// startProc puts the child in its own process group so that a timeout or SIGINT
// can kill the whole tree (sh plus whatever it spawned), not just the shell.
func startProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProc signals the child's entire process group.
func killProc(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
