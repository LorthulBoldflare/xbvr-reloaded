package transcode

import "testing"

func TestFilenameAlphaAgrees(t *testing.T) {
	name := OutputFilename("metaquest3", "slr-1", 2048, "180_sbs", true)
	if !OutputKeepsAlpha(name) || !FilenameAlphaAgrees(name, true) {
		t.Fatalf("alpha name: %s", name)
	}
	plain := SetPreserveAlpha(name, false)
	if OutputKeepsAlpha(plain) || !FilenameAlphaAgrees(plain, false) {
		t.Fatalf("cleared name: %s", plain)
	}
	if SetPreserveAlpha(plain, true) != name {
		t.Fatalf("restored name: %s", SetPreserveAlpha(plain, true))
	}
}

func TestDeviceKeyRoundTrip(t *testing.T) {
	target, level := SplitDevice(DeviceKey("metaquest2", "medium_plus"))
	if target != "metaquest2" || level != "medium_plus" {
		t.Fatalf("quest2: %s %s", target, level)
	}
	target, level = SplitDevice(DeviceKey("metaquest3", ""))
	if target != "metaquest3" || level != "" {
		t.Fatalf("quest3: %s %s", target, level)
	}
}

func TestAssertOutput(t *testing.T) {
	plan := Plan{Width: 4096, Height: 2048, FPS: 60, PreserveAlpha: true}
	if err := AssertOutput(plan, "yuva420p", 4096, 2048, "hevc", 60, "yuva420p10le"); err != nil {
		t.Fatal(err)
	}
	if err := AssertOutput(plan, "yuva420p", 4096, 2048, "hevc", 60, "yuv420p"); err == nil {
		t.Fatal("dropped stream alpha must be rejected")
	}
	opaque := plan
	opaque.PreserveAlpha = false
	if err := AssertOutput(opaque, "yuva420p", 4096, 2048, "hevc", 60, "yuv420p"); err != nil {
		t.Fatal(err)
	}
	if err := AssertOutput(plan, "yuv420p", 1920, 1080, "h264", 30, "yuv420p"); err == nil {
		t.Fatal("wrong geometry and codec must be rejected")
	}
}
