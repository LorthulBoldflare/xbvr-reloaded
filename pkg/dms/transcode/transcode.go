// Package transcode implements routines for transcoding to various kinds of
// receiver.
package transcode

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/ffprobe"
)

// killOnCloseReadCloser kills the transcode process when the reader is
// closed, so a client disconnect does not leave ffmpeg blocked on a full pipe
// forever.
type killOnCloseReadCloser struct {
	io.ReadCloser
	cmd *exec.Cmd
}

func (k killOnCloseReadCloser) Close() error {
	err := k.ReadCloser.Close()
	if k.cmd.Process != nil && (k.cmd.ProcessState == nil || !k.cmd.ProcessState.Exited()) {
		k.cmd.Process.Kill()
	}
	return err
}

// Invokes an external command and returns a reader from its stdout. The
// command is waited on asynchronously.
func transcodePipe(ctx context.Context, args []string, stderr io.Writer) (r io.ReadCloser, err error) {
	slog.InfoContext(ctx, "transcode command", "args", args)
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stderr = stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	err = cmd.Start()
	if err != nil {
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		if err != nil {
			slog.ErrorContext(ctx, "transcode command failed", "args", args, "error", err)
		}
	}()
	return killOnCloseReadCloser{ReadCloser: pipe, cmd: cmd}, nil
}

// Return a series of ffmpeg arguments that pick specific codecs for specific
// streams. This requires use of the -map flag.
func streamArgs(ctx context.Context, s map[string]interface{}) (ret []string) {
	defer func() {
		if len(ret) != 0 {
			ret = append(ret, []string{
				"-map", "0:" + strconv.Itoa(int(s["index"].(float64))),
			}...)
		}
	}()
	switch s["codec_type"] {
	case "video":
		/*
			if s["codec_name"] == "h264" {
				if i, _ := strconv.ParseInt(s["is_avc"], 0, 0); i != 0 {
					return []string{"-vcodec", "copy", "-sameq", "-vbsf", "h264_mp4toannexb"}
				}
			}
		*/
		return []string{"-target", "pal-dvd"}
	case "audio":
		if s["codec_name"] == "dca" {
			return []string{"-acodec", "ac3", "-ab", "224k", "-ac", "2"}
		} else {
			return []string{"-acodec", "copy"}
		}
	case "subtitle":
		return []string{"-scodec", "copy"}
	}
	return
}

func FormatDurationSexagesimal(ctx context.Context, d time.Duration) string {
	ns := d % time.Second
	d /= time.Second
	s := d % 60
	d /= 60
	m := d % 60
	d /= 60
	h := d
	ret := fmt.Sprintf("%d:%02d:%02d.%09d", h, m, s, ns)
	ret = strings.TrimRight(ret, "0")
	ret = strings.TrimRight(ret, ".")
	return ret
}

// Streams the desired file in the MPEG_PS_PAL DLNA profile.
func Transcode(ctx context.Context, path string, start, length time.Duration, stderr io.Writer) (r io.ReadCloser, err error) {
	args := []string{
		"ffmpeg",
		"-threads", strconv.FormatInt(int64(runtime.NumCPU()), 10),
		"-async", "1",
		"-ss", FormatDurationSexagesimal(ctx, start),
	}
	if length >= 0 {
		args = append(args, []string{
			"-t", FormatDurationSexagesimal(ctx, length),
		}...)
	}
	args = append(args, []string{
		"-i", path,
	}...)
	info, err := ffprobe.Run(path)
	if err != nil {
		return
	}
	for _, s := range info.Streams {
		args = append(args, streamArgs(ctx, s)...)
	}
	args = append(args, []string{"-f", "mpegts", "pipe:"}...)
	return transcodePipe(ctx, args, stderr)
}

// Returns a stream of Chromecast supported VP8.
func VP8Transcode(ctx context.Context, path string, start, length time.Duration, stderr io.Writer) (r io.ReadCloser, err error) {
	args := []string{
		"avconv",
		"-threads", strconv.FormatInt(int64(runtime.NumCPU()), 10),
		"-async", "1",
		"-ss", FormatDurationSexagesimal(ctx, start),
	}
	if length > 0 {
		args = append(args, []string{
			"-t", FormatDurationSexagesimal(ctx, length),
		}...)
	}
	args = append(args, []string{
		"-i", path,
		// "-deadline", "good",
		// "-c:v", "libvpx", "-crf", "10",
		"-f", "webm",
		"pipe:"}...)
	return transcodePipe(ctx, args, stderr)
}

// Returns a stream of Chromecast supported matroska.
func ChromecastTranscode(ctx context.Context, path string, start, length time.Duration, stderr io.Writer) (r io.ReadCloser, err error) {
	args := []string{
		"ffmpeg",
		"-ss", FormatDurationSexagesimal(ctx, start),
		"-i", path,
		"-c:v", "libx264", "-preset", "ultrafast", "-profile:v", "high", "-level", "5.0",
		"-movflags", "+faststart",
	}
	if length > 0 {
		args = append(args, []string{
			"-t", FormatDurationSexagesimal(ctx, length),
		}...)
	}
	args = append(args, []string{
		"-f", "mp4",
		"pipe:"}...)
	return transcodePipe(ctx, args, stderr)
}
