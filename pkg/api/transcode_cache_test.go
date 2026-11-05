package api

import (
	"testing"

	"github.com/xbapps/xbvr/pkg/models"
)

// transcodeCacheSnapshot must place the exact current-tier device into
// Matching and sum every other tier into Other, using the DB-recorded sizes.
func TestTranscodeCacheSnapshotGrouping(t *testing.T) {
	byDevice := map[string]models.TranscodeFileStats{
		"metaquest2_medium":       {Count: 2, Bytes: 3000},
		"metaquest2_medium_plus":  {Count: 1, Bytes: 500},
		"metaquest2_very_high":    {Count: 4, Bytes: 9000},
		"metaquest3":              {Count: 1, Bytes: 7000},
		"":                        {Count: 1, Bytes: 100}, // unparsable device
	}

	// current tier = metaquest2_medium
	out := transcodeCacheStatsFromMap("metaquest2_medium", byDevice)
	if out.TargetDevice != "metaquest2_medium" {
		t.Fatalf("targetDevice = %q", out.TargetDevice)
	}
	if out.Matching.Count != 2 || out.Matching.Bytes != 3000 {
		t.Fatalf("matching = %+v, want count 2 bytes 3000", out.Matching)
	}
	wantOtherCount, wantOtherBytes := 0, int64(0)
	for dev, st := range byDevice {
		if dev == "metaquest2_medium" {
			continue
		}
		wantOtherCount += st.Count
		wantOtherBytes += st.Bytes
	}
	if out.Other.Count != wantOtherCount || out.Other.Bytes != wantOtherBytes {
		t.Fatalf("other = %+v, want count %d bytes %d", out.Other, wantOtherCount, wantOtherBytes)
	}

	// A different current tier must re-bucket accordingly.
	out2 := transcodeCacheStatsFromMap("metaquest3", byDevice)
	if out2.Matching.Count != 1 || out2.Matching.Bytes != 7000 {
		t.Fatalf("matching(metaquest3) = %+v, want count 1 bytes 7000", out2.Matching)
	}
}
