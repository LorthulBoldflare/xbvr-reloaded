package models

import (
	"context"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/avast/retry-go/v4"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type File struct {
	ID        uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"created_at" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"updated_at" xbvrbackup:"-"`

	VolumeID    uint      `json:"volume_id" xbvrbackup:"-"`
	Volume      Volume    `json:"-" xbvrbackup:"-"`
	Path        string    `json:"path" xbvrbackup:"path"`
	Filename    string    `json:"filename" xbvrbackup:"filename"`
	Size        int64     `json:"size" xbvrbackup:"size"`
	OsHash      string    `json:"oshash" xbvrbackup:"oshash"`
	CreatedTime time.Time `json:"created_time" xbvrbackup:"created_time"`
	UpdatedTime time.Time `json:"updated_time" xbvrbackup:"updated_time"`

	Type    string `json:"type" xbvrbackup:"type"`
	SceneID uint   `gorm:"index" json:"scene_id" xbvrbackup:"-"`
	Scene   Scene  `json:"-" xbvrbackup:"-"`

	VideoWidth           int     `json:"video_width" xbvrbackup:"video_width"`
	VideoHeight          int     `json:"video_height" xbvrbackup:"video_height"`
	VideoBitRate         int     `json:"video_bitrate" xbvrbackup:"video_bitrate"`
	VideoAvgFrameRate    string  `json:"-" xbvrbackup:"video_avgfps"`
	VideoAvgFrameRateVal float64 `json:"video_avgfps_val" xbvrbackup:"video_avgfps_val"`
	VideoCodecName       string  `json:"video_codec_name" xbvrbackup:"video_codec_name"`
	VideoProfile         string  `json:"video_profile" xbvrbackup:"video_profile"`
	VideoLevel           int     `json:"video_level" xbvrbackup:"video_level"`
	VideoBitDepth        int     `json:"video_bit_depth" xbvrbackup:"video_bit_depth"`
	VideoPixFmt          string  `json:"video_pix_fmt" xbvrbackup:"video_pix_fmt"`
	VideoColorTransfer   string  `json:"video_color_transfer" xbvrbackup:"video_color_transfer"`
	VideoDuration        float64 `json:"duration" xbvrbackup:"duration"`
	VideoProjection      string  `json:"projection" xbvrbackup:"projection"`
	HasAlpha             bool    `json:"has_alpha" xbvrbackup:"has_alpha"`

	// TranscodeStatus is the Quest-target candidate classification
	// (models.TranscodeStatus: 0 none, 1 blue, 2 red, 3 orange, 4 green),
	// computed at scan time against the configured target device.
	TranscodeStatus int `json:"transcode_status" xbvrbackup:"transcode_status"`
	// DisplayName is the player-facing quality label (e.g. "Quest 2 high
	// (3072p)") set on transcoded variants; empty = derive from encoding.
	DisplayName string `json:"display_name" xbvrbackup:"display_name"`

	HasHeatmap          bool `json:"has_heatmap" xbvrbackup:"-"`
	IsSelectedScript    bool `json:"is_selected_script" xbvrbackup:"is_selected_script"`
	IsExported          bool `json:"is_exported" xbvrbackup:"-"`
	RefreshHeatmapCache bool `json:"refresh_heatmap_cache" xbvrbackup:"-"`
}

func (f *File) GetPath(ctx context.Context) string {
	ctx, span := XBVRTrace.Start(ctx, "models.File.GetPath")
	defer span.End()
	return filepath.Join(f.Path, f.Filename)
}

func (f *File) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.File.Save")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			return saveGeneric(ctx, db, f, f.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}

	return nil
}

func (f *File) GetIfExistByPK(ctx context.Context, id uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.File.GetIfExistByPK")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	got, err := gorm.G[File](db).Where("id = ?", id).First(ctx)
	if err == nil {
		*f = got
	}
	return err
}

func (f *File) Exists(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.File.Exists")
	defer span.End()
	switch f.Volume.Type {
	case "local":
		if _, err := os.Stat(f.GetPath(ctx)); os.IsNotExist(err) {
			return false
		}
		return true
	case "putio":
		// NOTE: we're assuming files weren't removed via Put.io web UI, so there's no need to check
		return true
	default:
		return false
	}
}

func (f *File) CalculateFramerate(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.File.CalculateFramerate")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	v1, err := strconv.ParseFloat(strings.Split(f.VideoAvgFrameRate, "/")[0], 64)
	if err != nil {
		return err
	}

	v2, err := strconv.ParseFloat(strings.Split(f.VideoAvgFrameRate, "/")[1], 64)
	if err != nil {
		return err
	}

	f.VideoAvgFrameRateVal = math.Ceil(v1 / v2)
	return nil
}
