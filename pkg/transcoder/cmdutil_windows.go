//go:build windows
// +build windows

package transcoder

import (
	"context"
	"os/exec"
	"syscall"

	. "github.com/xbapps/xbvr/pkg/otel"
)

// belowNormalPriorityClass keeps ffmpeg preview renders from affecting host
// responsiveness, the Windows equivalent of `nice -n 20`.
const belowNormalPriorityClass = 0x00004000

func buildCmdContext(ctx context.Context, name string, arg ...string) *exec.Cmd {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.buildCmdContext")
	defer span.End()
	cmd := exec.CommandContext(ctx, name, arg...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: belowNormalPriorityClass}
	return cmd
}

// lowerProcessPriority is a no-op on Windows: the priority class is set at
// process creation via CreationFlags.
func lowerProcessPriority(ctx context.Context, cmd *exec.Cmd) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.lowerProcessPriority")
	defer span.End()
}
