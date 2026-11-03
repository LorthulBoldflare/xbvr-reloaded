package ffprobe

import "testing"

func TestVideoStreamBitDepth(t *testing.T) {
	cases := []struct {
		name    string
		bitsRaw string
		pixFmt  string
		want    int
	}{
		{name: "bits_per_raw_sample wins", bitsRaw: "10", pixFmt: "yuv420p10le", want: 10},
		{name: "pix_fmt 10-bit fallback", bitsRaw: "", pixFmt: "yuv420p10le", want: 10},
		{name: "pix_fmt 12-bit fallback", bitsRaw: "", pixFmt: "yuv444p12le", want: 12},
		{name: "pix_fmt 9-bit fallback", bitsRaw: "", pixFmt: "yuv422p9be", want: 9},
		{name: "8-bit pix_fmt without token", bitsRaw: "", pixFmt: "yuv420p", want: 8},
		{name: "unparseable bits_raw falls back", bitsRaw: "n/a", pixFmt: "yuv420p", want: 8},
		{name: "zero bits_raw falls back", bitsRaw: "0", pixFmt: "yuv420p10le", want: 10},
		{name: "empty pix_fmt is unknown", bitsRaw: "", pixFmt: "", want: 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := (&Stream{BitsPerRawSample: c.bitsRaw, PixFmt: c.pixFmt}).BitDepth()
			if got != c.want {
				t.Fatalf("BitDepth() = %d, want %d", got, c.want)
			}
		})
	}
}
