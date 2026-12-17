package main

import (
	"context"
	"fmt"
	"io"
	"os"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcoder"
)

// runSceneTest asks XBVR for the source file of sceneID, maps its XBVR-side
// path through the -directory mappings, and checks that the mapped file is
// readable on this host. It prints a short report to out and returns the
// process exit code (0 = accessible).
func runSceneTest(ctx context.Context, client *apiClient, dirs transcoder.DirectoryMap, sceneID string, out io.Writer) int {
	ctx, span := XBVRTrace.Start(ctx, "main.runSceneTest")
	defer span.End()

	info, err := client.sceneFile(ctx, sceneID)
	if err != nil {
		fmt.Fprintf(out, "FAIL: API lookup for scene %s failed: %v\n", sceneID, err)
		return 1
	}
	localPath := dirs.ToLocal(info.Path)
	fmt.Fprintf(out, "scene:  %s (file %d: %s)\n", info.SceneID, info.FileID, info.Filename)
	if info.Width > 0 && info.Height > 0 {
		fmt.Fprintf(out, "media:  %dx%d, %d bytes\n", info.Width, info.Height, info.Size)
	} else {
		fmt.Fprintf(out, "media:  %d bytes\n", info.Size)
	}
	fmt.Fprintf(out, "xbvr:   %s\n", info.Path)
	fmt.Fprintf(out, "local:  %s\n", localPath)
	if localPath == info.Path {
		fmt.Fprintf(out, "map:    no directory mapping matched (path unchanged)\n")
	} else {
		fmt.Fprintf(out, "map:    %s -> %s\n", info.Path, localPath)
	}

	st, err := os.Stat(localPath)
	if err != nil {
		fmt.Fprintf(out, "FAIL: cannot stat mapped file: %v\n", err)
		return 1
	}
	if !st.Mode().IsRegular() {
		fmt.Fprintf(out, "FAIL: mapped path is not a regular file (mode %s)\n", st.Mode())
		return 1
	}
	f, err := os.Open(localPath)
	if err != nil {
		fmt.Fprintf(out, "FAIL: cannot open mapped file for reading: %v\n", err)
		return 1
	}
	buf := make([]byte, 1)
	_, rerr := f.Read(buf)
	f.Close()
	if rerr != nil && rerr != io.EOF {
		fmt.Fprintf(out, "FAIL: cannot read mapped file: %v\n", rerr)
		return 1
	}
	fmt.Fprintf(out, "access: OK (%d bytes readable)\n", st.Size())
	if info.Size > 0 && st.Size() != info.Size {
		fmt.Fprintf(out, "warning: mapped file size differs from XBVR (%d vs %d bytes)\n", st.Size(), info.Size)
	}
	return 0
}
