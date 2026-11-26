package transcoder

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/xbapps/xbvr/pkg/ffprobe"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
	"go.opentelemetry.io/otel/codes"
)

// ErrSkipped is returned when the source needs no encode (already optimal,
// non-VR, or no alpha-capable encoder). The worker reports it as a skip
// rather than a hard failure.
var ErrSkipped = errors.New("transcode skipped")

// ProgressFunc receives ffmpeg progress. outSec < 0 means only the speed changed.
type ProgressFunc func(outSec float64, speed string)

// transcodeTimeout bounds a single transcode. Full-library transcodes can be
// long, so this is far more generous than the preview snippet timeout.
const transcodeTimeout = 8 * time.Hour

// transcodeFilterThreads returns the value for ffmpeg's -filter_threads option,
// which parallelizes the software scale filter across CPU cores. Measured on an
// Apple M4: 1→4 threads is a ~2.5x speedup on the downscale step, saturating at
// 4 for 8K→4K. It currently returns a fixed constant, but is intentionally a
// function so it can later become load-dependent. Do NOT inline or constant-fold
// this value into the arg assembly — the intent is that it may adapt to system
// load in the future.
func transcodeFilterThreads() int {
	return 4
}

// transcodeExtraHWFrames returns the value for ffmpeg's -extra_hw_frames option.
// Extra hardware frames let the decode→scale→encode conversion pipeline buffer
// without stalling on frame-buffer pressure when hardware frames are in play
// (VideoToolbox / Vulkan). Do NOT fold this in; it may be tuned per device.
func transcodeExtraHWFrames() int {
	return 4
}

// rateControl holds the unified encode bitrates in bps for an output plan.
type rateControl struct {
	target  float64 // scaled source bitrate
	ceiling float64 // never exceed the source
	bufsize float64 // ceiling * 1.5, so rate control can breathe
}

// computeRateControl derives target/ceiling/bufsize for a transcode plan from
// the source, following the unified math shared by both encoders.
// ok is false when the source bitrate,
// resolution or frame rate is unknown (so the encoder gets no rate-control
// flags). Adjust the levers here to tune encode size globally.
func computeRateControl(srcBps int, srcW, srcH int, srcFPS float64, plan transcode.Plan) (rc rateControl, ok bool) {
	if srcBps <= 0 || srcW <= 0 || srcH <= 0 || srcFPS <= 0 {
		return rateControl{}, false
	}
	outFPS := plan.FPS
	if outFPS <= 0 {
		outFPS = srcFPS
	}
	if plan.Width <= 0 || plan.Height <= 0 || outFPS <= 0 {
		return rateControl{}, false
	}
	factor := (float64(plan.Width) * float64(plan.Height) * outFPS) /
		(float64(srcW) * float64(srcH) * srcFPS)
	target := min(float64(srcBps)*factor*2, float64(srcBps))
	ceiling := min(target*2, float64(srcBps))
	return rateControl{target: target, ceiling: ceiling, bufsize: ceiling * 1.5}, true
}

// streamHasAlphaPlane reports whether the source stream itself carries an
// alpha PLANE (ffprobe pix_fmt yuva*). SLR "passthrough"/mkx ALPHA sources
// are flagged HasAlpha from the filename but store the alpha PACKED INSIDE
// the frame pixels of a plain yuv420p stream; a uniform scale keeps color
// and packed alpha together, so those encode on the normal path. Only a
// genuine yuva stream needs the (currently encoder-unsupported) alpha path.
func streamHasAlphaPlane(src transcode.Media) bool {
	return transcode.HasStreamAlpha(src.VideoPixFmt)
}

// runTranscode executes one conversion with ffmpeg.
//
// Pipeline selection (verified against ffmpeg 9.0.2 on macOS):
//   - When a VideoToolbox HEVC encoder is available (macOS), decode is also
//     offloaded (-hwaccel videotoolbox) and the pixel format is the
//     HW-native one (nv12 / p010le). HW-accelled HEVC decode is the
//     dominant win; the software `scale` on the already-decoded frames is
//     cheap (verified ~1.09× realtime). scale_vt / hwupload does NOT
//     interoperate with hevc_videotoolbox in this build (encoder rejects
//     its frames), so the scale filter stays software.
//   - On other platforms the regular planar formats (yuv420p / yuv420p10le)
//     are used with whatever hardware/software HEVC encoder is present.
func runTranscode(ctx context.Context, src transcode.Media, sceneID string, plan transcode.Plan, outPath, scaler string, onProgress ProgressFunc) error {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.runTranscode")
	defer span.End()
	ffmpegPath, err := ResolveFFmpeg(ctx)
	if err != nil {
		return fmt.Errorf("ffmpeg not available: %w", err)
	}
	if plan.NoOp {
		return fmt.Errorf("%w: %s", ErrSkipped, plan.Reason)
	}

	// PreserveAlpha is XBVR's decision (Ignore alpha is reflected in the
	// output filename). A yuva stream is encoded with an alpha plane only
	// when the plan still asks for it.
	needAlpha := streamHasAlphaPlane(src) && plan.PreserveAlpha
	enc, err := selectEncoder(ctx, ffmpegPath, needAlpha, src, plan)
	if err != nil {
		return err
	}

	// -nostats silences the \r frame chatter; -progress pipe:2 emits machine
	// progress lines we parse for per-variant percent + speed.
	args := []string{"-y", "-nostats", "-progress", "pipe:2"}
	args = append(args, "-filter_threads", strconv.Itoa(transcodeFilterThreads()))
	if enc.hwDecode != "" {
		args = append(args, "-hwaccel", enc.hwDecode)
		// Extra HW frames keep the decode→scale→encode pipe from stalling on
		// hardware-frame-buffer pressure. Only relevant when we HW-decode.
		args = append(args, "-extra_hw_frames", strconv.Itoa(transcodeExtraHWFrames()))
	}
	args = append(args, "-i", src.FilePath())

	// Video filter chain (software scaler) + the encoder's target pixel format.
	args = append(args, "-vf", scalerFilterArgs(plan, enc.pixFmt, scaler))

	// Encoder: codec, quality/rate args, profile, pixel format, level.
	args = append(args, "-c:v", enc.codec)
	args = append(args, enc.args...)
	args = append(args, "-profile:v", enc.profile, "-pix_fmt", enc.pixFmt)
	level := float64(plan.LevelIDC) / 30.0
	args = append(args, enc.levelArgs(level)...)

	// Audio: pass through when already AAC, otherwise transcode to AAC 256k.
	audioCodec := sourceAudioCodec(ctx, src.FilePath())
	if audioCodec == "aac" {
		args = append(args, "-c:a", "copy")
	} else {
		args = append(args, "-c:a", "aac", "-b:a", "256k")
	}

	args = append(args,
		"-f", "mp4",
		"-movflags", "+faststart",
		"-metadata", "target_device="+plan.Device,
		"-metadata", "xbvr_scene_id="+sceneID,
	)
	args = append(args, outPath)

	slog.InfoContext(ctx, "Starting transcode",
		"source", src.Filename, "output", outPath,
		"encoder", enc.codec, "hwDecode", enc.hwDecode, "pix_fmt", enc.pixFmt, "profile", enc.profile,
		"scaler", scaler,
		"width", plan.Width, "height", plan.Height,
		"fps", plan.FPS, "device", plan.Device, "alpha", needAlpha)

	return runTranscodeFFmpeg(ctx, src.VideoDuration, onProgress, ffmpegPath, args...)
}

// encoderSel is the outcome of selectEncoder: everything the encoder contributes
// to the command line, grouped so the assembler needs no per-encoder branches.
type encoderSel struct {
	codec    string   // `-c:v` value
	args     []string // encoder quality/rate args (preset, -b:v/-maxrate/-bufsize, ...)
	profile  string   // HEVC profile tag (main / main10)
	pixFmt   string   // pixel format the encoder consumes AND the scaler must emit
	hwDecode string   // `-hwaccel` value (e.g. videotoolbox) or "" for software decode
	// levelArgs returns the level-control args for a given HEVC level idc
	// (x265 uses -x265-params; every other encoder uses -level).
	levelArgs func(level float64) []string
}

// scalerFilterArgs builds the `-vf` chain: an optional software downscale
// (using the configured scaler), the plan's fps adjustment, and finally the
// pixel format the encoder expects. It is shared by every encoder/decoder combo,
// since the target encoder always consumes software frames here.
func scalerFilterArgs(plan transcode.Plan, pixFmt, scaler string) string {
	if !validScaler(scaler) {
		scaler = "lanczos"
	}
	var vf []string
	if plan.Downscale {
		vf = append(vf, fmt.Sprintf("scale=%d:%d:flags=%s", plan.Width, plan.Height, scaler))
	}
	if plan.FPSFilter != "" {
		vf = append(vf, plan.FPSFilter)
	}
	vf = append(vf, "format="+pixFmt)
	return strings.Join(vf, ",")
}

// selectEncoder determines the HEVC encoder plus its quality args, profile,
// pixel format, and whether HW decode is used (A: VideoToolbox primary; E:
// libx265 fallback). It is compartmentalized from the decoder/scaler so the
// caller just appends enc.args / enc.levelArgs() and never branches per encoder.
//
//   - When the SOURCE STREAM carries an alpha plane (pix_fmt yuva* — see
//     streamHasAlphaPlane) and IgnoreAlpha is false, an encoder that can
//     encode the alpha plane is required. No mainstream HEVC build does
//     (libx265 only with a non-default alpha build; VideoToolbox/NVENC/...
//     never), so the transcode is skipped with a clear reason instead of
//     running a guaranteed-failing encode. Sources with alpha PACKED INSIDE
//     the frame (SLR passthrough/mkx filenames over plain yuv420p streams)
//     are NOT alpha here — they take the normal path and the packed alpha
//     scales along with the picture.
//   - When no alpha plane is needed, the first available hardware HEVC
//     encoder is always picked. The pixel format is the HW-native one for
//     the source class: nv12 for 8-bit SDR, p010le for 10-bit / HDR — both
//     avoid the CPU format-conversion cost of yuv420p10le. libx265
//     (yuv420p10le) is the fallback only when no HW encoder is available.
//
// profile (main for 8-bit, main10 for 10-bit), pixel format and level are
// carried on the returned encoderSel. hwDecode is non-empty when the encoder is
// VideoToolbox and no alpha plane is carried (so HW decode is offloaded); a
// stream-alpha encode stays on software decode end to end.
//
// Both VideoToolbox and libx265 receive the shared ABR rate control (see
// hevcRateControlArgs): VideoToolbox has no CRF, and libx265 runs in ABR mode so
// the two encoders behave consistently.
func selectEncoder(ctx context.Context, ffmpegPath string, needAlpha bool, src transcode.Media, plan transcode.Plan) (encoderSel, error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.selectEncoder")
	defer span.End()
	tenBit := src.VideoBitDepth >= 10 || isHDR(src)
	hw, hasHW := hwHevcEncoder(ctx, ffmpegPath, needAlpha)
	isVT := hasHW && hw.encoder == "hevc_videotoolbox"
	codec := "libx265"
	if hasHW {
		codec = hw.encoder
	}
	hwDecode := ""
	if hasHW && isVT && !needAlpha {
		hwDecode = "videotoolbox"
	}
	rc := func(extra []string) encoderSel {
		// Both encoders share the unified ABR rate control; it is appended to
		// any encoder-specific quality args (libx265's preset).
		args := append(append([]string{}, extra...), hevcRateControlArgs(ctx, src, plan)...)
		return encoderSel{
			codec:    codec,
			args:     args,
			hwDecode: hwDecode,
			levelArgs: func(level float64) []string {
				if codec == "libx265" {
					return []string{"-x265-params", fmt.Sprintf("level-idc=%.1f", level)}
				}
				return []string{"-level", fmt.Sprintf("%.1f", level)}
			},
		}
	}

	if needAlpha {
		// Stream-alpha path: only an encoder explicitly declared
		// supportsAlpha may take it (hwHevcEncoder filters the rest). The
		// former libx265 yuva420p10le "notional fallback" is gone: standard
		// libx265 builds reject alpha at encoder open ("does not support
		// alpha layer encoding"), so the attempt only ever wasted queue
		// slots — skip with a clear reason instead.
		if hasHW {
			e := rc(hw.args)
			e.profile, e.pixFmt = "main10", "yuva420p10le"
			return e, nil
		}
		return encoderSel{}, fmt.Errorf("%w: no alpha-capable HEVC encoder for source pix_fmt %s (enable IgnoreAlpha to encode it opaque)", ErrSkipped, src.VideoPixFmt)
	}

	if hasHW {
		e := rc(hw.args)
		if isVT {
			// VideoToolbox: HW-native pixel formats + HW-accelerated decode.
			// nv12 for 8-bit SDR, p010le for 10-bit / HDR.
			if tenBit {
				e.profile, e.pixFmt = "main10", "p010le"
			} else {
				e.profile, e.pixFmt = "main", "nv12"
			}
		} else {
			// Other HW encoders (NVENC/QSV/AMF/...): regular planar formats.
			if tenBit {
				e.profile, e.pixFmt = "main10", "yuv420p10le"
			} else {
				e.profile, e.pixFmt = "main", "yuv420p"
			}
		}
		return e, nil
	}

	// Software fallback: libx265 with the generic planar format.
	e := rc([]string{"-preset", "slow"})
	if tenBit {
		e.profile, e.pixFmt = "main10", "yuv420p10le"
	} else {
		e.profile, e.pixFmt = "main", "yuv420p"
	}
	return e, nil
}

// hevcRateControlArgs computes the -b:v / -maxrate / -bufsize flags for an HEVC
// transcode from the source's probed stream data and the transcode plan. It is
// shared by the VideoToolbox encoder (which has no CRF — rate control is its
// only size lever) and libx265 (which we run in ABR mode so both encoders are
// unified). It returns nil when the source bit rate is unknown, in which case
// the encoder runs with its default (no explicit rate control).
//
// Rationale: VideoToolbox has no CRF-like constant-quality mode — its only
// reliable size control is rate control. Rather than a fixed, coarse -q:v, we
// derive a target bit rate by scaling the source bit rate by the ratio of
// pixels-per-second between the output and the source. This keeps the effective
// per-pixel bit budget constant as resolution and/or frame rate change, which
// is the natural invariant for transcoding VR video for a headset. The scaled
// budget is then doubled: a strict per-pixel scale produced unsatisfactory
// blocking and artifacts on large downscales, so rescaled transcodes get up to
// twice the source's per-pixel rate (still capped at the source bitrate). The
// same values are fed to libx265 as ABR (rate-control) mode so the two
// encoders behave consistently:
//
//	factor  = (outW * outH * outFPS) / (srcW * srcH * srcFPS)
//	target  = min(srcBitrate * factor * 2, srcBitrate)  // scaled budget ×2, never above the source
//	ceiling = min(target * 2, srcBitrate)  // the cap; never exceed the source
//	bufsize = ceiling * 1.5              // 1.5-2x the ceiling for rate control to breathe
//
// Examples:
//
//	1024x512@120 at 60 Mbps -> 1024x512@60 : factor 0.5 → target 60M, ceiling 60M, bufsize 90M
//	8192x4096@60  at 83 Mbps -> 4096x2048@60: factor 0.25 → target ~41.5M, ceiling 83M, bufsize 124.5M
func hevcRateControlArgs(ctx context.Context, src transcode.Media, plan transcode.Plan) []string {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.hevcRateControlArgs")
	defer span.End()

	rc, ok := computeRateControl(src.VideoBitRate, src.VideoWidth, src.VideoHeight, src.VideoAvgFrameRateVal, plan)
	if !ok {
		return nil
	}

	kbps := func(bps float64) string {
		return fmt.Sprintf("%dK", int(bps/1000+0.5))
	}

	args := []string{
		"-b:v", kbps(rc.target),
		"-maxrate", kbps(rc.ceiling),
		"-bufsize", kbps(rc.bufsize),
	}
	slog.InfoContext(ctx, "Computed rate control",
		"srcBitrate", src.VideoBitRate,
		"target", kbps(rc.target), "ceiling", kbps(rc.ceiling), "bufsize", kbps(rc.bufsize))
	return args
}

// isHDR reports whether the source carries an HDR transfer (PQ / HLG).
func isHDR(src transcode.Media) bool {
	switch src.VideoColorTransfer {
	case "smpte2084", "arib-std-b67":
		return true
	}
	return false
}

type hwEncoder struct {
	encoder       string
	args          []string // encoder-specific quality options (no profile/pix_fmt/level — applied uniformly)
	supportsAlpha bool     // can encode yuva420p10le (HEVC with alpha plane)
}

// hwHevcEncoder returns the first available hardware HEVC encoder. When
// needAlpha is true it is restricted to encoders that support alpha; when
// false it returns the first available in preference order.
//
// Preference order: VideoToolbox (macOS), NVENC, QSV, AMF, VAAPI, Vulkan.
// No current mainstream HW HEVC encoder encodes the alpha plane, so every
// candidate has supportsAlpha=false; a stream-alpha source then finds no
// encoder and selectEncoder skips it. Set supportsAlpha=true for an encoder
// once one is added.
func hwHevcEncoder(ctx context.Context, ffmpegPath string, needAlpha bool) (hwEncoder, bool) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.hwHevcEncoder")
	defer span.End()
	caps, err := detectFFmpegCapabilities(ctx, ffmpegPath)
	if err != nil {
		return hwEncoder{}, false
	}
	candidates := []hwEncoder{
		// VideoToolbox has no CRF: its size is controlled via rate control, so
		// it takes no fixed -q:v here — runTranscode supplies -b:v/-maxrate/
		// -bufsize computed from the source (see hevcRateControlArgs).
		{encoder: "hevc_videotoolbox", args: nil},
		{encoder: "hevc_nvenc", args: []string{"-rc", "vbr", "-cq", "21", "-preset", "p6", "-tune", "hq"}},
		{encoder: "hevc_qsv", args: []string{"-global_quality", "21", "-preset", "slow"}},
		{encoder: "hevc_amf", args: []string{"-quality", "balanced"}},
		{encoder: "hevc_vaapi", args: []string{}},
		{encoder: "hevc_vulkan", args: []string{}},
	}
	for _, c := range candidates {
		if needAlpha && !c.supportsAlpha {
			continue
		}
		if caps.hasEncoder(ctx, c.encoder) {
			return c, true
		}
	}
	return hwEncoder{}, false
}

// sourceAudioCodec ffprobes the source and returns the first audio stream's
// codec name ("" on any failure — the caller then transcodes to AAC).
func sourceAudioCodec(ctx context.Context, path string) string {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.sourceAudioCodec")
	defer span.End()
	probe, err := ffprobe.GetProbeData(ctx, path, 30*time.Second)
	if err != nil || probe == nil {
		return ""
	}
	for _, s := range probe.Streams {
		if s.CodecType == "audio" {
			return s.CodecName
		}
	}
	return ""
}

// runTranscodeFFmpeg runs ffmpeg at lowered priority with a generous timeout.
// It feeds ffmpeg `-nostats -progress pipe:2` and scans stderr for
// out_time/speed lines, forwarding them to onProgress. Cancelling ctx kills
// the process (the worker does that when XBVR cancels the job).
func runTranscodeFFmpeg(ctx context.Context, durationSeconds float64, onProgress ProgressFunc, path string, args ...string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "transcoder.runTranscodeFFmpeg")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, transcodeTimeout)
	defer cancel()

	cmd := buildCmdContext(ctx, path, args...)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg failed to start: %w", err)
	}
	lowerProcessPriority(ctx, cmd)

	// Scan stderr: -nostats keeps the frame-line chatter out, so what's left
	// are -progress key=value lines and real diagnostics. out_time keys come
	// in three forms: out_time_us (µs), out_time_ms (also µs), and
	// out_time (HH:MM:SS.ffffff). Non-progress lines are kept as a bounded
	// error tail.
	scanDone := make(chan struct{})
	var errLines []string
	go func() {
		defer close(scanDone)
		scanner := bufio.NewScanner(stderrPipe)
		for scanner.Scan() {
			l := strings.TrimSpace(scanner.Text())
			switch {
			case strings.HasPrefix(l, "out_time_us=") || strings.HasPrefix(l, "out_time_ms="):
				v := l[strings.Index(l, "=")+1:]
				if us, err := strconv.ParseFloat(v, 64); err == nil && onProgress != nil {
					onProgress(us/1e6, "")
				}
			case strings.HasPrefix(l, "out_time="):
				if secs, err := parseProgressTime(l[strings.Index(l, "=")+1:]); err == nil && onProgress != nil {
					onProgress(secs, "")
				}
			case strings.HasPrefix(l, "speed="):
				speed := strings.TrimSpace(strings.TrimSuffix(l[strings.Index(l, "=")+1:], "x"))
				if speed != "" && onProgress != nil {
					onProgress(-1, speed+"x")
				}
			case l != "" && !strings.Contains(l, "="):
				errLines = append(errLines, l)
				if len(errLines) > 20 {
					errLines = errLines[1:]
				}
			}
		}
		// A scan error (e.g. one line over bufio's 64KB limit) stops progress
		// parsing for the rest of the run — surface it instead of silently
		// freezing the percent readout.
		if serr := scanner.Err(); serr != nil {
			slog.WarnContext(ctx, "ffmpeg progress scan stopped early", "error", serr)
		}
	}()

	if err := cmd.Wait(); err != nil {
		<-scanDone
		tail := strings.Join(errLines, "\n")
		if len(tail) > 500 {
			tail = "..." + tail[len(tail)-500:]
		}
		if ctx.Err() == context.DeadlineExceeded {
			return fmt.Errorf("ffmpeg timed out after %v: %s", transcodeTimeout, tail)
		}
		if ctx.Err() == context.Canceled {
			return fmt.Errorf("ffmpeg stopped by user request")
		}
		return fmt.Errorf("ffmpeg failed: %w: %s", err, tail)
	}
	<-scanDone
	return nil
}

// parseProgressTime parses ffmpeg's out_time value ("HH:MM:SS.ffffff") into
// seconds.
func parseProgressTime(s string) (float64, error) {
	parts := strings.SplitN(strings.TrimSpace(s), ":", 3)
	if len(parts) != 3 {
		return 0, fmt.Errorf("bad out_time %q", s)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	sec, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, fmt.Errorf("bad out_time %q", s)
	}
	return float64(h*3600+m*60) + sec, nil
}
