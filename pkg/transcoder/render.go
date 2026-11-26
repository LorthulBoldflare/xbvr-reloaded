package transcoder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/xbapps/xbvr/pkg/ffprobe"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
)

// SnippetProgress reports how many snippets of a preview have been rendered.
type SnippetProgress func(done, total int)

// RenderPreview builds a preview mp4 at destFile from inputFile. Cancelling
// ctx stops the in-flight ffmpeg. onSnippet may be nil.
func RenderPreview(ctx context.Context, inputFile string, destFile string, videoProjection string, startTime int, snippetLength float64, snippetAmount int, resolution int, extraSnippet bool, onSnippet SnippetProgress) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.RenderPreview")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	tmpPath, err := os.MkdirTemp("", "xbvr-preview-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpPath)

	ffmpegPath, err := ResolveFFmpeg(ctx)
	if err != nil {
		return err
	}

	ffdata, err := ffprobe.GetProbeData(ctx, inputFile, time.Second*10)
	if err != nil {
		return err
	}
	vs := ffdata.GetFirstVideoStream()
	if vs == nil {
		return errors.New("no video stream found")
	}
	dur := ffdata.Format.DurationSeconds

	crop := "iw/2:ih:iw/2:ih" // LR videos
	rect := cropRect{w: vs.Width / 2, h: vs.Height, x: vs.Width / 2, y: 0}
	if vs.Height == vs.Width {
		crop = "iw/2:ih/2:iw/4:ih/2" // TB videos
		rect = cropRect{w: vs.Width / 2, h: vs.Height / 2, x: vs.Width / 4, y: vs.Height / 2}
	}
	flat := videoProjection == "flat"
	if flat {
		crop = "iw:ih:iw:ih" // flat videos
		rect = cropRect{w: vs.Width, h: vs.Height, x: 0, y: 0}
	}

	engine, err := newPreviewTranscoder(
		ctx, ffmpegPath, inputFile, vs.CodecName, vs.PixFmt, vs.Width, vs.Height, flat, crop, rect, resolution, snippetLength, startTime,
	)
	if err != nil {
		return err
	}

	total := snippetAmount
	if extraSnippet && dur/float64(snippetAmount) > 150 {
		total++
	}
	report := func(done int) {
		if onSnippet != nil {
			onSnippet(done, total)
		}
	}

	interval := (dur - float64(startTime)) / float64(snippetAmount)
	for i := 1; i <= snippetAmount; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		start := time.Duration(float64(i)*interval+float64(startTime)) * time.Second
		snippetFile := filepath.Join(tmpPath, fmt.Sprintf("%v.mp4", i))
		if err := engine.renderSnippet(ctx, start, snippetFile); err != nil {
			return err
		}
		report(i)
	}

	if extraSnippet && dur/float64(snippetAmount) > float64(150) {
		if err := ctx.Err(); err != nil {
			return err
		}
		snippetAmount = snippetAmount + 1
		start := time.Duration(dur-float64(150)) * time.Second
		snippetFile := filepath.Join(tmpPath, fmt.Sprintf("%v.mp4", snippetAmount))
		if err := engine.renderSnippet(ctx, start, snippetFile); err != nil {
			return err
		}
		report(snippetAmount)
	}

	concatFile := filepath.Join(tmpPath, "concat.txt")
	f, err := os.Create(concatFile)
	if err != nil {
		return err
	}
	for i := 1; i <= snippetAmount; i++ {
		f.WriteString(fmt.Sprintf("file '%v.mp4'\n", i))
	}
	f.Close()

	if err := os.MkdirAll(filepath.Dir(destFile), os.ModePerm); err != nil {
		return err
	}
	args := []string{
		"-y",
		"-f", "concat",
		"-safe", "0",
		"-i", filepath.ToSlash(concatFile),
		"-c", "copy",
		filepath.ToSlash(destFile),
	}
	return runFFmpeg(ctx, ffmpegPath, args...)
}
