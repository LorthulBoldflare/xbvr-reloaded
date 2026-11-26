package models

import (
	"context"
	"regexp"
	"sort"
	"strings"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
	"gorm.io/gorm"
)

// transcodeOutputPrefix marks transcoded variant files. They live inside the
// source volume directories (not a cache dir), so cache sizing and cleanup
// find them by filename in the files table rather than by walking a directory.
const transcodeOutputPrefix = transcode.OutputPrefix

// TranscodeFileInfo describes one transcoded output file row — the fields the
// cache size/delete flows and metrics need. Size comes from the files table,
// never from probing disk at runtime.
type TranscodeFileInfo struct {
	FileID uint
	Device string
	Size   int64
}

// transcodeDeviceRe matches a transcode output filename and captures the
// target device/tier token that follows the prefix. The alternatives are
// sorted longest-first so a device that is a strict prefix of another
// (metaquest2_medium vs metaquest2_medium_plus) is captured whole.
var transcodeDeviceRe = buildTranscodeDeviceRe()

func buildTranscodeDeviceRe() *regexp.Regexp {
	targets := TranscodeTargets()
	sort.Slice(targets, func(i, j int) bool { return len(targets[i].Device) > len(targets[j].Device) })
	var b strings.Builder
	b.WriteString("^" + regexp.QuoteMeta(transcodeOutputPrefix) + "(")
	for i, t := range targets {
		if i > 0 {
			b.WriteString("|")
		}
		b.WriteString(regexp.QuoteMeta(t.Device))
	}
	b.WriteString(")_")
	return regexp.MustCompile(b.String())
}

// TranscodeDeviceFromFilename returns the target device/tier token embedded in
// a transcode output filename, or "" for a non-transcode / unparsable name.
func TranscodeDeviceFromFilename(filename string) string {
	m := transcodeDeviceRe.FindStringSubmatch(filename)
	if m == nil {
		return ""
	}
	return m[1]
}

// TranscodeFileStats aggregates the count and total byte size of a group of
// transcoded output files.
type TranscodeFileStats struct {
	Count int
	Bytes int64
}

// aggregateTranscodeByDevice groups raw transcode file info by the device
// token embedded in each filename. Pure: no DB access, so it is unit-testable.
func aggregateTranscodeByDevice(files []TranscodeFileInfo) map[string]TranscodeFileStats {
	byDevice := map[string]TranscodeFileStats{}
	for _, f := range files {
		st := byDevice[f.Device]
		st.Count++
		st.Bytes += f.Size
		byDevice[f.Device] = st
	}
	return byDevice
}

// TranscodeCacheByDevice loads every transcoded output and groups its
// count/size by the device/tier embedded in the filename.
func TranscodeCacheByDevice(ctx context.Context) (map[string]TranscodeFileStats, error) {
	files, err := ListTranscodeFiles(ctx)
	if err != nil {
		return nil, err
	}
	return aggregateTranscodeByDevice(files), nil
}

// ListTranscodeFiles returns every transcoded output file row with its
// DB-recorded size and parsed device/tier.
func ListTranscodeFiles(ctx context.Context) ([]TranscodeFileInfo, error) {
	ctx, span := XBVRTrace.Start(ctx, "models.ListTranscodeFiles")
	defer span.End()
	db, _ := GetDB(ctx)

	files, err := gorm.G[File](db).Where("filename LIKE ?", transcodeOutputPrefix+"%").Find(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]TranscodeFileInfo, 0, len(files))
	for _, f := range files {
		out = append(out, TranscodeFileInfo{FileID: f.ID, Device: TranscodeDeviceFromFilename(f.Filename), Size: f.Size})
	}
	return out, nil
}
