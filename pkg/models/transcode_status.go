package models

import "github.com/xbapps/xbvr/pkg/transcode"

// The planner lives in pkg/transcode so the external worker can use it
// without importing this package (and therefore without opening the
// database). The names below are the same types the rest of XBVR already
// calls; they are not a second copy.

type TranscodeStatus = transcode.Status

const (
	TranscodeStatusNone   = transcode.StatusNone
	TranscodeStatusBlue   = transcode.StatusBlue
	TranscodeStatusRed    = transcode.StatusRed
	TranscodeStatusOrange = transcode.StatusOrange
	TranscodeStatusGreen  = transcode.StatusGreen
)

const (
	hevcLevel50 = transcode.HEVCLevel50
	hevcLevel51 = transcode.HEVCLevel51
	hevcLevel52 = transcode.HEVCLevel52
	hevcLevel60 = transcode.HEVCLevel60
	hevcLevel61 = transcode.HEVCLevel61
	hevcLevel62 = transcode.HEVCLevel62
)

type TranscodeFamily = transcode.Family

var (
	Quest2Family = transcode.Quest2Family
	Quest3Family = transcode.Quest3Family
)

type TranscodeTarget = transcode.Target
type TranscodePlan = transcode.Plan

func TranscodeTargets() []TranscodeTarget { return transcode.Targets() }

func TranscodeTargetForDevice(device string) (TranscodeTarget, bool) {
	return transcode.TargetForDevice(device)
}

func TranscodeFamilyForDevice(device string) TranscodeFamily {
	return transcode.FamilyForDevice(device)
}

func HevcLevelIDC(width, height int, fps float64, maxIDC int) int {
	return transcode.HevcLevelIDC(width, height, fps, maxIDC)
}

// MediaOf copies the probed fields the planner reads off a files row.
func MediaOf(f File) transcode.Media {
	return transcode.Media{
		ID:                   f.ID,
		Path:                 f.Path,
		Filename:             f.Filename,
		VideoWidth:           f.VideoWidth,
		VideoHeight:          f.VideoHeight,
		VideoBitRate:         f.VideoBitRate,
		VideoAvgFrameRateVal: f.VideoAvgFrameRateVal,
		VideoCodecName:       f.VideoCodecName,
		VideoProfile:         f.VideoProfile,
		VideoLevel:           f.VideoLevel,
		VideoBitDepth:        f.VideoBitDepth,
		VideoPixFmt:          f.VideoPixFmt,
		VideoColorTransfer:   f.VideoColorTransfer,
		VideoDuration:        f.VideoDuration,
		VideoProjection:      f.VideoProjection,
		HasAlpha:             f.HasAlpha,
	}
}

func ClassifyFile(f File, fam TranscodeFamily) TranscodeStatus {
	return transcode.Classify(MediaOf(f), fam)
}

func PlanTranscode(t TranscodeTarget, f File, sceneID string) TranscodePlan {
	return t.Plan(MediaOf(f), sceneID)
}

// SceneTranscodeStatus aggregates the per-file statuses of a scene to the
// least severe classified color. Returns TranscodeStatusNone when no file
// is classified. This reads the stored column, so it stays next to File.
func SceneTranscodeStatus(files []File) TranscodeStatus {
	best := TranscodeStatusNone
	for _, f := range files {
		if f.Type != "video" {
			continue
		}
		if s := TranscodeStatus(f.TranscodeStatus); s > best {
			best = s
		}
	}
	return best
}
