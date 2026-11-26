//go:build !windows
// +build !windows

package transcoder

import (
	"context"
	"os/exec"

	. "github.com/xbapps/xbvr/pkg/otel"
	"golang.org/x/sys/unix"
)

// lowPriorityNice matches `nice -n 20` to keep ffmpeg preview renders from
// affecting host responsiveness. Values above the platform maximum are
// clamped by the kernel.
const lowPriorityNice = 20

func buildCmdContext(ctx context.Context, name string, arg ...string) *exec.Cmd {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.buildCmdContext")
	defer span.End()
	return exec.CommandContext(ctx, name, arg...)
}

// lowerProcessPriority demotes a started process to background priority.
// Errors are ignored: the render must proceed even if demotion fails.
func lowerProcessPriority(ctx context.Context, cmd *exec.Cmd) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.lowerProcessPriority")
	defer span.End()
	if cmd.Process != nil {
		_ = unix.Setpriority(unix.PRIO_PROCESS, cmd.Process.Pid, lowPriorityNice)
	}
}
