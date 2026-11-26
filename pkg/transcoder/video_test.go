package transcoder

import (
	"context"
	"errors"
	"testing"

	"github.com/xbapps/xbvr/pkg/transcode"
)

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
