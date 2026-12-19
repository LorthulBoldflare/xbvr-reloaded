package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var (
	cacheImagesBytesGauge, _      = Meter().Float64Gauge("xbvr.cache.images_bytes", metric.WithDescription("Size in bytes of the image cache"))
	cachePreviewsBytesGauge, _    = Meter().Float64Gauge("xbvr.cache.previews_bytes", metric.WithDescription("Size in bytes of the preview video cache"))
	cacheSearchIndexBytesGauge, _ = Meter().Float64Gauge("xbvr.cache.searchindex_bytes", metric.WithDescription("Size in bytes of the search index cache"))
	// Per-tier transcode output gauges (attribute tier = target device key).
	transcodeFilesGauge, _ = Meter().Int64Gauge("xbvr.transcode.files", metric.WithDescription("Number of transcoded output files, bucketed by target tier"))
	transcodeBytesGauge, _ = Meter().Int64Gauge("xbvr.transcode.bytes", metric.WithDescription("Total size in bytes of transcoded outputs, bucketed by target tier"))
)

// refreshTranscodeGauges records the per-tier transcode file count and byte
// totals, bucketed by the target device key embedded in each output filename.
func refreshTranscodeGauges(ctx context.Context, byDevice map[string]models.TranscodeFileStats) {
	for _, t := range models.TranscodeTargets() {
		attrs := metric.WithAttributes(attribute.String("tier", t.Device))
		st := byDevice[t.Device]
		transcodeFilesGauge.Record(ctx, int64(st.Count), attrs)
		transcodeBytesGauge.Record(ctx, st.Bytes, attrs)
	}
}

func CalculateCacheSizes(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CalculateCacheSizes")
	defer span.End()
	config.State.CacheSize.Images, _ = common.DirSize(ctx, common.ImgDir)
	config.State.CacheSize.Previews, _ = common.DirSize(ctx, common.VideoPreviewDir)
	config.State.CacheSize.SearchIndex, _ = common.DirSize(ctx, common.IndexDirV2)

	cacheImagesBytesGauge.Record(ctx, float64(config.State.CacheSize.Images))
	cachePreviewsBytesGauge.Record(ctx, float64(config.State.CacheSize.Previews))
	cacheSearchIndexBytesGauge.Record(ctx, float64(config.State.CacheSize.SearchIndex))

	config.SaveState(ctx)
}
