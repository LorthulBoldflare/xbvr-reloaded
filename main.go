package main

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/server"
	"github.com/xbapps/xbvr/pkg/tasks"
)

var version = "CURRENT"
var commit = "HEAD"
var branch = "master"
var date = "moment ago"

func main() {
	ctx := context.Background()

	// Graceful shutdown: on SIGTERM/SIGINT (e.g. deploy pkill), stop the
	// transcode queue first so in-flight ffmpeg children are canceled instead
	// of being orphaned to write into the next process's paths, then exit
	// after giving the cancel watchers a moment to land.
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		<-sigCtx.Done()
		tasks.StopTranscodeGeneration(sigCtx)
		time.Sleep(2 * time.Second)
		FatalExit(sigCtx, 0)
	}()

	server.StartServer(ctx, version, commit, branch, date)
}
