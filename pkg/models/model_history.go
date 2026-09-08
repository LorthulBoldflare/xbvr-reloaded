package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"
	"time"

	"github.com/avast/retry-go/v4"
)

type History struct {
	ID        uint      `gorm:"primary_key" json:"id" xbvrbackup:"-"`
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

	return db.Where(&History{ID: id}).First(o).Error
}

func (o *History) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.History.Save")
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
}

func (o *History) Delete(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.History.Delete")
	defer span.End()
	db, _ := GetDB(ctx)
	db.Delete(&o)
}
