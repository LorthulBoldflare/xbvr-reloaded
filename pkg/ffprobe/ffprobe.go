package ffprobe

import (
	"context"
	"errors"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
)

var (
	// ErrBinNotFound is returned when the ffprobe binary was not found
	ErrBinNotFound = errors.New("ffprobe bin not found")
	// ErrTimeout is returned when the ffprobe process did not succeed within the given time
	ErrTimeout = errors.New("process timeout exceeded")

	binPath = "ffprobe"
)

// SetFFProbeBinPath sets the global path to find and execute the ffprobe program
func SetFFProbeBinPath(ctx context.Context, newBinPath string) {
	ctx, span := XBVRTrace.Start(ctx, "ffprobe.SetFFProbeBinPath")
	defer span.End()
	binPath = newBinPath
}

// GetProbeData is used for probing the given media file using ffprobe with a set timeout.
// The timeout can be provided to kill the process if it takes too long to determine
// the files information.
// Note: It is probably better to pass a ctx that already carries a deadline and use
// GetProbeDataContext() directly, as it is more flexible.
func GetProbeData(ctx context.Context, filePath string, timeout time.Duration) (data *ProbeData, err error) {
	ctx, span := XBVRTrace.Start(ctx, "ffprobe.GetProbeData")
	defer span.End()
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "error")
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	return GetProbeDataContext(ctx, filePath)
}
