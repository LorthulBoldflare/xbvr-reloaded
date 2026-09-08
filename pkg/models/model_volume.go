package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/putdotio/go-putio"
	"golang.org/x/oauth2"
)

type Volume struct {
	ID        uint      `gorm:"primary_key" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"-"`

	Type           string    `json:"type" xbvrbackup:""`
	Path           string    `json:"path" xbvrbackup:""`
	Metadata       string    `json:"metadata" xbvrbackup:""`
	LastScan       time.Time `json:"last_scan" xbvrbackup:""`
	IsEnabled      bool      `json:"-" xbvrbackup:""`
	IsAvailable    bool      `json:"is_available" xbvrbackup:"-"`
	FileCount      int       `gorm:"-" json:"file_count" xbvrbackup:"-"`
	UnmatchedCount int       `gorm:"-" json:"unmatched_count" xbvrbackup:"-"`
	TotalSize      int64     `gorm:"-" json:"total_size" xbvrbackup:"-"`
}

func IsDirectoryEmpty(ctx context.Context, name string) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "models.IsDirectoryEmpty")
	defer span.End()
	f, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()

	_, err = f.ReadDir(1)
	if err == io.EOF {
		return true, nil
	}
	return false, err
}

func (o *Volume) IsMounted(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.IsMounted")
	defer span.End()
	switch o.Type {
	case "local":
		if _, err := os.Stat(o.Path); os.IsNotExist(err) {
			return false
		}
		if isEmpty, err := IsDirectoryEmpty(ctx, o.Path); isEmpty || err != nil {
			return false
		}
		return true
	case "putio":
		return true
	default:
		return false
	}
}

func (o *Volume) Save(ctx context.Context) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			err := db.Save(&o).Error
			if err != nil {
				return err
			}
			return nil
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		os.Exit(1)
	}

	return nil
}

func (o *Volume) Files(ctx context.Context) []File {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.Files")
	defer span.End()
	var allFiles []File
	db, _ := GetDB(ctx)
	db.Preload("Volume").Where("volume_id = ?", o.ID).Find(&allFiles)
	return allFiles
}

func (o *Volume) GetPutIOClient(ctx context.Context) *putio.Client {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.GetPutIOClient")
	defer span.End()
	tokenSource := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: o.Metadata})
	oauthClient := oauth2.NewClient(ctx, tokenSource)
	return putio.NewClient(oauthClient)
}

func CheckVolumes(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.CheckVolumes")
	defer span.End()
	db, _ := GetDB(ctx)

	var vol []Volume
	db.Find(&vol)

	var files []File
	for i := range vol {
		isMounted := vol[i].IsMounted(ctx)
		if isMounted != vol[i].IsAvailable {
			vol[i].IsAvailable = vol[i].IsMounted(ctx)
			vol[i].Save(ctx)

			// update the status of any scene with a file on that volume
			db.
				Model(&files).
				Where("volume_id = ?", vol[i].ID).
				Find(&files)
			for _, file := range files {
				var scene Scene
				scene.GetIfExistByPK(ctx, file.SceneID)
				scene.UpdateStatus(ctx)
			}
		}
	}
}
