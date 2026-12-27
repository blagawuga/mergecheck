package run

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"time"
)

// runCommand executes the repo's setup or test command in dir and returns its
// output and verdict.
//
// The verdict is VerdictTimeout only when the per-run timeout elapsed, and
// VerdictInterrupted when the parent context was cancelled (SIGINT). The two are
// distinguished so a timeout can never masquerade as a pass, and an interrupt
// can never be reported as a timeout.
func runCommand(ctx context.Context, dir, command string, timeout time.Duration) (output, verdict string) {
	cctx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		cctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := shellCommand(cctx, command)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	startProc(cmd)
	// Replace the default kill with a process-group kill so that whatever the
	// test command spawned dies with it.
	cmd.Cancel = func() error { return killProc(cmd) }
	// If a grandchild keeps the output pipe open after the kill, stop waiting.
	cmd.WaitDelay = 5 * time.Second

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	err := cmd.Run()
	// Nothing the command left running may outlive the scratch tree.
	_ = killProc(cmd)
	output = buf.String()
	// A suite that exits 0 but leaves a background process holding the output
	// open has still passed.
	if err == nil || (errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() && cctx.Err() == nil) {
		return output, VerdictPass
	}
	if cctx.Err() == context.DeadlineExceeded {
		return output, VerdictTimeout
	}
	if ctx.Err() != nil {
		return output, VerdictInterrupted
	}
	return output, VerdictFail
}
