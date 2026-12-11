package run

import (
	"bytes"
	"context"
	"os"
	"time"
)

// runTests executes the repo's test command in dir and reports the outcome.
//
// timedOut is true only when the per-run timeout elapsed; interrupted is true
// when the parent context was cancelled (SIGINT). The two are distinguished so
// a timeout can never masquerade as a pass, and an interrupt can never be
// reported as a timeout.
func runTests(ctx context.Context, dir, command string, timeout time.Duration) (output string, passed, timedOut, interrupted bool) {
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
	output = buf.String()
	if err == nil {
		return output, true, false, false
	}
	if cctx.Err() == context.DeadlineExceeded {
		return output, false, true, false
	}
	if ctx.Err() != nil {
		return output, false, false, true
	}
	return output, false, false, false
}
