package models

import (
	"context"
	"io"
	"log/slog"
	"os"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/avast/retry-go/v4"
	"github.com/putdotio/go-putio"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

type Volume struct {
	ID        uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"-"`

	Type           string    `json:"type" xbvrbackup:""`
	Path           string    `json:"path" xbvrbackup:""`
	Metadata       string    `json:"metadata" xbvrbackup:""`
	LastScan       time.Time `json:"last_scan" xbvrbackup:""`
	IsEnabled      bool      `json:"-" xbvrbackup:""`
	IsAvailable    bool      `json:"is_available" xbvrbackup:"-"`
	// Computed by raw SQL in api.ConfigResource.listStorage; readable so GORM
	// scans the raw columns into them, but never written or migrated.
	FileCount      int   `gorm:"->;-:migration" json:"file_count" xbvrbackup:"-"`
	UnmatchedCount int   `gorm:"->;-:migration" json:"unmatched_count" xbvrbackup:"-"`
	TotalSize      int64 `gorm:"->;-:migration" json:"total_size" xbvrbackup:"-"`
}

func IsDirectoryEmpty(ctx context.Context, name string) (ret1 bool, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.IsDirectoryEmpty")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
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

func (o *Volume) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.Save")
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
			return saveGeneric(ctx, db, o, o.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}

	return nil
}

func (o *Volume) Files(ctx context.Context) []File {
	ctx, span := XBVRTrace.Start(ctx, "models.Volume.Files")
	defer span.End()
	db, _ := GetDB(ctx)
	allFiles, _ := gorm.G[File](db).Preload("Volume", nil).Where("volume_id = ?", o.ID).Find(ctx)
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
	vol, _ = gorm.G[Volume](db).Find(ctx)

	for i := range vol {
		isMounted := vol[i].IsMounted(ctx)
		if isMounted != vol[i].IsAvailable {
			vol[i].IsAvailable = vol[i].IsMounted(ctx)
			vol[i].Save(ctx)

			// update the status of any scene with a file on that volume
			files, _ := gorm.G[File](db).Where("volume_id = ?", vol[i].ID).Find(ctx)
			for _, file := range files {
				var scene Scene
				scene.GetIfExistByPK(ctx, file.SceneID)
				scene.UpdateStatus(ctx)
			}
		}
	}
}
