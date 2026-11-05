package models

import "testing"

// The target device token embedded in a transcode output filename must be
// parsed as the FULL device key — in particular, a device that is a strict
// prefix of another (metaquest2_medium vs metaquest2_medium_plus) must not be
// truncated.
func TestTranscodeDeviceFromFilename(t *testing.T) {
	cases := []struct {
		name string
		file string
		want string
	}{
		{
			name: "medium plus not truncated to medium",
			file: "XBVR_transcode_metaquest2_medium_plus_slr-1_hevc_2048-monoscopic.mp4",
			want: "metaquest2_medium_plus",
		},
		{
			name: "medium exact",
			file: "XBVR_transcode_metaquest2_medium_slr-1_hevc_2048-monoscopic.mp4",
			want: "metaquest2_medium",
		},
		{
			name: "very high not truncated to high",
			file: "XBVR_transcode_metaquest2_very_high_slr-1_hevc_5632-monoscopic.mp4",
			want: "metaquest2_very_high",
		},
		{
			name: "ultra low not truncated to low",
			file: "XBVR_transcode_metaquest2_ultra_low_slr-2_hevc_4096-monoscopic.mp4",
			want: "metaquest2_ultra_low",
		},
		{
			name: "quest3",
			file: "XBVR_transcode_metaquest3_slr-3_hevc_7680-monoscopic.mp4",
			want: "metaquest3",
		},
		{
			name: "non transcode returns empty",
			file: "some_other_video.mp4",
			want: "",
		},
		{
			name: "unknown device returns empty",
			file: "XBVR_transcode_not_a_device_slr-1_hevc_4096-monoscopic.mp4",
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TranscodeDeviceFromFilename(c.file); got != c.want {
				t.Fatalf("TranscodeDeviceFromFilename(%q) = %q, want %q", c.file, got, c.want)
			}
		})
	}
}

// Aggregation must count files and sum their DB-recorded sizes per device.
func TestAggregateTranscodeByDevice(t *testing.T) {
	files := []TranscodeFileInfo{
		{FileID: 1, Device: "metaquest2_medium", Size: 1000},
		{FileID: 2, Device: "metaquest2_medium", Size: 2000},
		{FileID: 3, Device: "metaquest2_medium_plus", Size: 500},
		{FileID: 4, Device: "metaquest3", Size: 9000},
		{FileID: 5, Device: "", Size: 700}, // unparsable device still counted
	}
	byDevice := aggregateTranscodeByDevice(files)

	if got := byDevice["metaquest2_medium"]; got.Count != 2 || got.Bytes != 3000 {
		t.Fatalf("metaquest2_medium stats = %+v, want count 2 bytes 3000", got)
	}
	if got := byDevice["metaquest2_medium_plus"]; got.Count != 1 || got.Bytes != 500 {
		t.Fatalf("metaquest2_medium_plus stats = %+v, want count 1 bytes 500", got)
	}
	if got := byDevice["metaquest3"]; got.Count != 1 || got.Bytes != 9000 {
		t.Fatalf("metaquest3 stats = %+v, want count 1 bytes 9000", got)
	}
	if got := byDevice[""]; got.Count != 1 || got.Bytes != 700 {
		t.Fatalf("unknown-device stats = %+v, want count 1 bytes 700", got)
	}
}
