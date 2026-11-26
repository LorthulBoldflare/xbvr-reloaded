package transcoder

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"time"

	"github.com/xbapps/xbvr/pkg/ffprobe"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
)

// ExecuteTranscode encodes to outPath (the .tmp path). scaler is a swscale
// flag; unknown values fall back to lanczos. The plan, including
// PreserveAlpha, comes from the caller.
func ExecuteTranscode(ctx context.Context, src transcode.Media, sceneID string, plan transcode.Plan, outPath, scaler string, onProgress ProgressFunc) error {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ExecuteTranscode")
	defer span.End()
	return runTranscode(ctx, src, sceneID, plan, outPath, NormalizeScaler(scaler), onProgress)
}

// ProbeSource reads the media fields the planner needs from the file at path.
func ProbeSource(ctx context.Context, path string) (transcode.Media, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.ProbeSource")
	defer span.End()
	data, err := ffprobe.GetProbeData(ctx, path, 30*time.Second)
	if err != nil {
		return transcode.Media{}, err
	}
	vs := data.GetFirstVideoStream()
	if vs == nil {
		return transcode.Media{}, errors.New("no video stream found")
	}
	f := transcode.Media{
		Path:               filepath.Dir(path),
		Filename:           filepath.Base(path),
		VideoWidth:         vs.Width,
		VideoHeight:        vs.Height,
		VideoCodecName:     vs.CodecName,
		VideoProfile:       vs.Profile,
		VideoLevel:         vs.Level,
		VideoBitDepth:      vs.BitDepth(),
		VideoPixFmt:        vs.PixFmt,
		VideoColorTransfer: vs.ColorTransfer,
		VideoProjection:    "180_sbs",
	}
	if vs.BitRate != "" {
		f.VideoBitRate, _ = strconv.Atoi(vs.BitRate)
	}
	if dur, err := strconv.ParseFloat(vs.Duration, 64); err == nil {
		f.VideoDuration = dur
	} else if data.Format.DurationSeconds > 0 {
		f.VideoDuration = data.Format.DurationSeconds
	}
	f.VideoAvgFrameRateVal = transcode.FrameRate(vs.AvgFrameRate)
	return f, nil
}
