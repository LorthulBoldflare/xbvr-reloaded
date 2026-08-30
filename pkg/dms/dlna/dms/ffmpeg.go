package dms

import (
	"context"
	"os/exec"
	"runtime"
	"syscall"
)

func suppressFFmpegProbeDataErrors(ctx context.Context, probeErr error) (err error) {
	if probeErr == nil {
		return
	}
	err = probeErr
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		return
	}
	waitStat, ok := exitErr.Sys().(syscall.WaitStatus)
	if !ok {
		return
	}
	code := waitStat.ExitStatus()
	if runtime.GOOS == "windows" {
		if code == -1094995529 {
			err = nil
		}
	} else if code == 183 {
		err = nil
	}
	return
}
