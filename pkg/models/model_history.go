package models

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/avast/retry-go/v4"
	"gorm.io/gorm"
	. "github.com/xbapps/xbvr/pkg/otel"
)

type History struct {
	ID        uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"created_at-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"updated_at"`

	SceneID   uint      `json:"scene_id" xbvrbackup:"-"`
	TimeStart time.Time `json:"time_start" xbvrbackup:"time_start"`
	TimeEnd   time.Time `json:"time_end" xbvrbackup:"time_end"`
	Duration  float64   `json:"duration" xbvrbackup:"duration"`
}

func (o *History) GetIfExist(ctx context.Context, id uint) error {
	ctx, span := XBVRTrace.Start(ctx, "models.History.GetIfExist")
	defer span.End()
	db, _ := GetDB(ctx)

	got, err := gorm.G[History](db).Where("id = ?", id).First(ctx)
	if err == nil {
		*o = got
	}
	return err
}

func (o *History) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.History.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			return saveGeneric(ctx, db, o, o.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		os.Exit(1)
	}
}

func (o *History) Delete(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.History.Delete")
	defer span.End()
	db, _ := GetDB(ctx)
	gorm.G[History](db).Where("id = ?", o.ID).Delete(ctx)
}
