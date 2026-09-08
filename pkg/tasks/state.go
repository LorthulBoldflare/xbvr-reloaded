package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"
	"io/fs"
	"strings"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/ui"
	"go.opentelemetry.io/otel/metric"
)

var (
	cacheImagesBytesGauge, _      = Meter().Float64Gauge("xbvr.cache.images_bytes", metric.WithDescription("Size in bytes of the image cache"))
	cachePreviewsBytesGauge, _    = Meter().Float64Gauge("xbvr.cache.previews_bytes", metric.WithDescription("Size in bytes of the preview video cache"))
	cacheSearchIndexBytesGauge, _ = Meter().Float64Gauge("xbvr.cache.searchindex_bytes", metric.WithDescription("Size in bytes of the search index cache"))
)

func UpdateState(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.UpdateState")
	defer span.End()
	// DLNA
	var dlnaImages []string
	// ui.Assets may be nil when built without legacy_ui tag
	if err := fs.WalkDir(ui.Assets, "dist/dlna", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d != nil && !d.IsDir() {
			dlnaImages = append(dlnaImages, path)
		}
		return nil
	}); err != nil {
		// Ignore errors from missing embedded assets
	}

	config.State.DLNA.Images = make([]string, 0)
	for _, v := range dlnaImages {
		config.State.DLNA.Images = append(config.State.DLNA.Images, strings.Replace(strings.Split(v, "/")[2], ".png", "", -1))
	}

	config.State.DLNA.Running = IsDMSStarted(ctx)
	config.State.DLNA.RecentIP = config.RecentIPAddresses

	config.SaveState(ctx)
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
