package transcode

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// FrameRate parses ffprobe's "num/den" average and ceils it, matching
// models.File.CalculateFramerate.
func FrameRate(avg string) float64 {
	parts := strings.Split(avg, "/")
	if len(parts) != 2 {
		return 0
	}
	n, err1 := strconv.ParseFloat(parts[0], 64)
	d, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || d == 0 {
		return 0
	}
	return math.Ceil(n / d)
}

// ErrOutputMismatch means the file the worker produced does not match the
// plan XBVR assigned. The file must not be registered.
var ErrOutputMismatch = errors.New("transcode output does not match the plan")

// AssertOutput checks the probed output against the plan XBVR computed.
// srcPixFmt is the source stream's pixel format: a yuva source keeps a yuva
// plane only when the plan still preserves alpha. Packed alpha is not visible
// to ffprobe and is not checked here.
func AssertOutput(plan Plan, srcPixFmt string, width, height int, codec string, fps float64, pixFmt string) error {
	if plan.Width <= 0 || plan.Height <= 0 || plan.FPS <= 0 {
		return fmt.Errorf("%w: plan has no output geometry", ErrOutputMismatch)
	}
	if width != plan.Width || height != plan.Height {
		return fmt.Errorf("%w: dimensions %dx%d, plan %dx%d", ErrOutputMismatch, width, height, plan.Width, plan.Height)
	}
	c := strings.ToLower(codec)
	if c != "hevc" && c != "h265" {
		return fmt.Errorf("%w: codec %q", ErrOutputMismatch, codec)
	}
	if math.Abs(fps-plan.FPS) > 1 {
		return fmt.Errorf("%w: fps %v, plan %v", ErrOutputMismatch, fps, plan.FPS)
	}
	wantPlane := HasStreamAlpha(srcPixFmt) && plan.PreserveAlpha
	if HasStreamAlpha(pixFmt) != wantPlane {
		return fmt.Errorf("%w: pix_fmt %q, stream alpha wanted %v", ErrOutputMismatch, pixFmt, wantPlane)
	}
	return nil
}
