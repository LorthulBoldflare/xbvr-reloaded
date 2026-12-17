package transcoder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xbapps/xbvr/pkg/transcode"
)

// stubHwHevcEncoder forces hardware-encoder selection to a known outcome so
// the selection logic can be tested on any host, and returns a restore func.
func stubHwHevcEncoder(enc hwEncoder, ok bool) func() {
	prev := hwHevcEncoder
	hwHevcEncoder = func(context.Context, string, bool) (hwEncoder, bool) {
		return enc, ok
	}
	return func() { hwHevcEncoder = prev }
}

func TestHevcRateControlArgs(t *testing.T) {
	// Factor = (outW*outH*outFPS)/(srcW*srcH*srcFPS);
	// target = min(srcBitrate*factor*2, srcBitrate);
	// ceiling = min(target*2, srcBitrate); bufsize = ceiling*1.5.
	cases := []struct {
		name string
		src  transcode.Media
		plan transcode.Plan
		want []string
	}{
		{
			name: "halve-fps",
			src:  transcode.Media{VideoWidth: 1024, VideoHeight: 512, VideoAvgFrameRateVal: 120, VideoBitRate: 60_000_000},
			plan: transcode.Plan{Width: 1024, Height: 512, FPS: 60},
			want: []string{"-b:v", "60000K", "-maxrate", "60000K", "-bufsize", "90000K"},
		},
		{
			name: "quarter-pixels",
			src:  transcode.Media{VideoWidth: 8192, VideoHeight: 4096, VideoAvgFrameRateVal: 60, VideoBitRate: 83_000_000},
			plan: transcode.Plan{Width: 4096, Height: 2048, FPS: 60},
			want: []string{"-b:v", "41500K", "-maxrate", "83000K", "-bufsize", "124500K"},
		},
		{
			name: "unchanged",
			src:  transcode.Media{VideoWidth: 4096, VideoHeight: 2048, VideoAvgFrameRateVal: 60, VideoBitRate: 12_000_000},
			plan: transcode.Plan{Width: 4096, Height: 2048, FPS: 60},
			want: []string{"-b:v", "12000K", "-maxrate", "12000K", "-bufsize", "18000K"},
		},
		{
			name: "no-bitrate",
			src:  transcode.Media{VideoWidth: 8192, VideoHeight: 4096, VideoAvgFrameRateVal: 60, VideoBitRate: 0},
			plan: transcode.Plan{Width: 4096, Height: 2048, FPS: 60},
			want: nil,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := hevcRateControlArgs(t.Context(), c.src, c.plan)
			if c.want == nil {
				if got != nil {
					t.Fatalf("expected nil, got %v", got)
				}
				return
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestScalerFilterArgs(t *testing.T) {
	plan := transcode.Plan{
		Width: 4096, Height: 2048, Downscale: true, FPSFilter: "framestep=2",
	}
	got := scalerFilterArgs(plan, "p010le", "bilinear")
	want := "scale=4096:2048:flags=bilinear,framestep=2,format=p010le"
	if got != want {
		t.Fatalf("scalerFilterArgs:\n got %q\nwant %q", got, want)
	}

	plan = transcode.Plan{Width: 8192, Height: 4096, Downscale: false}
	if got := scalerFilterArgs(plan, "nv12", "lanczos"); got != "format=nv12" {
		t.Fatalf("no-downscale chain: got %q", got)
	}
}

func TestSelectEncoderSkipsStreamAlpha(t *testing.T) {
	src := transcode.Media{VideoPixFmt: "yuva420p10le", VideoBitDepth: 10, VideoWidth: 4096, VideoHeight: 2048, VideoBitRate: 20_000_000, VideoAvgFrameRateVal: 60}
	plan := transcode.Plan{Width: 4096, Height: 2048, FPS: 60, LevelIDC: 153, PreserveAlpha: true}
	_, err := selectEncoder(context.Background(), "ffmpeg", true, src, plan)
	if err == nil {
		t.Fatal("expected skip for stream-alpha with no alpha-capable encoder")
	}
	if !errors.Is(err, ErrSkipped) {
		t.Fatalf("want ErrSkipped, got %v", err)
	}
}

// TestHwScalerFilterArgs covers the full-GPU filter chain. The critical
// property is that it never contains a software `format=` filter, which would
// pull hardware frames back through system memory and make the encoder reject
// them ("Impossible to convert between the formats").
func TestHwScalerFilterArgs(t *testing.T) {
	enc := encoderSel{pixFmt: "nv12", hwScaleFilter: "scale_vaapi"}

	got := hwScalerFilterArgs(transcode.Plan{Width: 4096, Height: 2048, Downscale: true}, enc)
	if want := "scale_vaapi=w=4096:h=2048:format=nv12"; got != want {
		t.Fatalf("downscale chain:\n got %q\nwant %q", got, want)
	}

	got = hwScalerFilterArgs(transcode.Plan{Width: 4096, Height: 2048, Downscale: true, FPSFilter: "fps=30"}, enc)
	if want := "scale_vaapi=w=4096:h=2048:format=nv12,fps=30"; got != want {
		t.Fatalf("downscale+fps chain:\n got %q\nwant %q", got, want)
	}

	// No downscale and no fps change: the chain would be empty, which ffmpeg
	// rejects. `null` passes hardware frames through untouched.
	if got := hwScalerFilterArgs(transcode.Plan{Width: 6144, Height: 3072}, enc); got != "null" {
		t.Fatalf("passthrough chain: got %q, want \"null\"", got)
	}

	// fps-only still must not gain a format filter.
	got = hwScalerFilterArgs(transcode.Plan{Width: 6144, Height: 3072, FPSFilter: "fps=30"}, enc)
	if want := "fps=30"; got != want {
		t.Fatalf("fps-only chain:\n got %q\nwant %q", got, want)
	}

	// The chain must never contain a standalone software `format=` FILTER.
	// Note `format=nv12` as an ARGUMENT of scale_vaapi is correct and
	// expected; what breaks the pipeline is `format=` as its own filter in
	// the comma-separated chain, which downloads frames to system memory.
	for _, plan := range []transcode.Plan{
		{Width: 4096, Height: 2048, Downscale: true},
		{Width: 4096, Height: 2048, Downscale: true, FPSFilter: "fps=30"},
		{Width: 6144, Height: 3072},
		{Width: 6144, Height: 3072, FPSFilter: "fps=30"},
	} {
		for _, filter := range strings.Split(hwScalerFilterArgs(plan, enc), ",") {
			if strings.HasPrefix(filter, "format=") {
				t.Fatalf("hw chain must not contain a standalone software format filter: %q", hwScalerFilterArgs(plan, enc))
			}
		}
	}
}

// TestHwHevcCandidatesPreferenceOrder pins the encoder preference order and
// the per-encoder frame handling. VideoToolbox must stay FIRST and must stay a
// software-frame encoder: it is the macOS path, where scale_vt does not
// interoperate with hevc_videotoolbox, so giving it a hardware-frame chain
// would break every transcode on the Mac.
func TestHwHevcCandidatesPreferenceOrder(t *testing.T) {
	got := hwHevcCandidates()
	wantOrder := []string{
		"hevc_videotoolbox", "hevc_nvenc", "hevc_qsv", "hevc_amf", "hevc_vaapi", "hevc_vulkan",
	}
	if len(got) != len(wantOrder) {
		t.Fatalf("got %d candidates, want %d", len(got), len(wantOrder))
	}
	for i, want := range wantOrder {
		if got[i].encoder != want {
			t.Fatalf("candidate %d: got %q, want %q", i, got[i].encoder, want)
		}
	}

	byName := map[string]hwEncoder{}
	for _, c := range got {
		byName[c.encoder] = c
	}

	// macOS: software frames, no device, no GPU scale filter.
	vt := byName["hevc_videotoolbox"]
	if vt.hwFrames || vt.hwDevice != "" || vt.scaleFilter != "" {
		t.Fatalf("hevc_videotoolbox must consume software frames, got %+v", vt)
	}

	// Full-GPU encoders must carry a device AND a matching scale filter;
	// one without the other produces an invalid command line.
	for _, name := range []string{"hevc_nvenc", "hevc_vaapi", "hevc_vulkan"} {
		c := byName[name]
		if !c.hwFrames {
			t.Fatalf("%s should use hardware frames", name)
		}
		if c.hwDevice == "" || c.scaleFilter == "" || c.hwaccel == "" {
			t.Fatalf("%s needs hwDevice+scaleFilter+hwaccel, got %+v", name, c)
		}
	}

	// NVENC runs through CUDA: NVDEC + scale_cuda and p010le for 10-bit.
	nv := byName["hevc_nvenc"]
	if nv.hwaccel != "cuda" || nv.scaleFilter != "scale_cuda" || !strings.Contains(nv.hwDevice, "cuda") {
		t.Fatalf("hevc_nvenc must use the CUDA full-GPU pipeline, got %+v", nv)
	}
	if nv.hwTenBitFormat != "p010le" {
		t.Fatalf("hevc_nvenc 10-bit format = %q, want p010le", nv.hwTenBitFormat)
	}
	if va := byName["hevc_vaapi"]; va.hwTenBitFormat != "" {
		t.Fatalf("hevc_vaapi should keep the default p010 10-bit format, got %q", va.hwTenBitFormat)
	}

	// Software-frame HW encoders must NOT request a GPU chain.
	for _, name := range []string{"hevc_qsv", "hevc_amf"} {
		if c := byName[name]; c.hwFrames {
			t.Fatalf("%s is wired as a software-frame encoder; hwFrames must be false", name)
		}
	}

	// No candidate claims alpha support, so a stream-alpha source is skipped
	// rather than failing at encoder open.
	for _, c := range got {
		if c.supportsAlpha {
			t.Fatalf("%s claims alpha support; the alpha path assumes none do", c.encoder)
		}
	}
}

// TestSelectEncoderHWPipelineFormats verifies that a full-GPU selection emits
// hardware-native pixel formats and the device wiring, and that the
// software-frame encoders are untouched by the change.
func TestSelectEncoderHWPipelineFormats(t *testing.T) {
	plan := transcode.Plan{Width: 4096, Height: 2048, FPS: 60, LevelIDC: 180, Downscale: true}

	cases := []struct {
		name        string
		enc         hwEncoder
		tenBit      bool
		wantPixFmt  string
		wantProfile string
		wantHWChain bool
	}{
		{"vaapi-8bit", hwEncoder{encoder: "hevc_vaapi", hwDevice: "vaapi=xbvrhw:/dev/dri/renderD128", hwFrames: true, hwaccel: "vaapi", scaleFilter: "scale_vaapi"}, false, "nv12", "main", true},
		{"vaapi-10bit", hwEncoder{encoder: "hevc_vaapi", hwDevice: "vaapi=xbvrhw:/dev/dri/renderD128", hwFrames: true, hwaccel: "vaapi", scaleFilter: "scale_vaapi"}, true, "p010", "main10", true},
		{"videotoolbox-8bit", hwEncoder{encoder: "hevc_videotoolbox"}, false, "nv12", "main", false},
		{"videotoolbox-10bit", hwEncoder{encoder: "hevc_videotoolbox"}, true, "p010le", "main10", false},
		{"nvenc-8bit", hwEncoder{encoder: "hevc_nvenc", hwDevice: "cuda=xbvrhw", hwFrames: true, hwaccel: "cuda", scaleFilter: "scale_cuda", hwTenBitFormat: "p010le"}, false, "nv12", "main", true},
		{"nvenc-10bit", hwEncoder{encoder: "hevc_nvenc", hwDevice: "cuda=xbvrhw", hwFrames: true, hwaccel: "cuda", scaleFilter: "scale_cuda", hwTenBitFormat: "p010le"}, true, "p010le", "main10", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			restore := stubHwHevcEncoder(c.enc, true)
			defer restore()

			src := transcode.Media{VideoWidth: 6144, VideoHeight: 3072, VideoBitRate: 30_000_000, VideoAvgFrameRateVal: 60}
			if c.tenBit {
				src.VideoBitDepth = 10
			}
			enc, err := selectEncoder(t.Context(), "ffmpeg", false, src, plan)
			if err != nil {
				t.Fatalf("selectEncoder: %v", err)
			}
			if enc.pixFmt != c.wantPixFmt {
				t.Errorf("pixFmt: got %q, want %q", enc.pixFmt, c.wantPixFmt)
			}
			if enc.profile != c.wantProfile {
				t.Errorf("profile: got %q, want %q", enc.profile, c.wantProfile)
			}
			if enc.hwPipeline() != c.wantHWChain {
				t.Errorf("hwPipeline: got %v, want %v", enc.hwPipeline(), c.wantHWChain)
			}
			if c.wantHWChain {
				if enc.hwDevice == "" || enc.hwOutputFormat == "" || enc.hwScaleFilter == "" {
					t.Errorf("full-GPU selection missing device wiring: %+v", enc)
				}
			} else if enc.hwDevice != "" || enc.hwOutputFormat != "" {
				t.Errorf("software-frame selection must not set device wiring: %+v", enc)
			}
			// Level args use -level for every encoder except libx265.
			if lvl := enc.levelArgs(6.0); lvl[0] != "-level" {
				t.Errorf("levelArgs: got %v", lvl)
			}
		})
	}
}

// TestSelectEncoderSoftwareFallback covers the no-hardware case: libx265 with
// planar formats, a software filter chain, and x265-style level args.
func TestSelectEncoderSoftwareFallback(t *testing.T) {
	restore := stubHwHevcEncoder(hwEncoder{}, false)
	defer restore()

	src := transcode.Media{VideoWidth: 6144, VideoHeight: 3072, VideoBitRate: 30_000_000, VideoAvgFrameRateVal: 60}
	plan := transcode.Plan{Width: 4096, Height: 2048, FPS: 60, LevelIDC: 180, Downscale: true}
	enc, err := selectEncoder(t.Context(), "ffmpeg", false, src, plan)
	if err != nil {
		t.Fatalf("selectEncoder: %v", err)
	}
	if enc.codec != "libx265" {
		t.Fatalf("codec: got %q, want libx265", enc.codec)
	}
	if enc.hwPipeline() {
		t.Fatal("software fallback must not request a GPU chain")
	}
	if enc.pixFmt != "yuv420p" {
		t.Fatalf("pixFmt: got %q, want yuv420p", enc.pixFmt)
	}
	if lvl := enc.levelArgs(6.0); lvl[0] != "-x265-params" {
		t.Fatalf("libx265 level args: got %v", lvl)
	}
}
