package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"

	"github.com/avast/retry-go/v4"
)

type Action struct {
	ID uint `gorm:"primary_key" json:"id"  xbvrbackup:"-"`

	SceneID       string `json:"scene_id" xbvrbackup:"scene_id"`
	ActionType    string `json:"action_type" xbvrbackup:"action_type"`
	ChangedColumn string `json:"changed_column" xbvrbackup:"changed_column"`
	NewValue      string `json:"new_value" sql:"type:text;" xbvrbackup:"new_value"`
}

func (a *Action) GetIfExist(ctx context.Context, id uint) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Action.GetIfExist")
	defer span.End()
	db, _ := GetDB(ctx)

	return db.Where(&Action{ID: id}).First(a).Error
}

func (a *Action) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.Action.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			err := db.Save(&a).Error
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

func AddAction(ctx context.Context, sceneID string, actionType string, changedColumn string, newValue string) {
	ctx, span := XBVRTrace.Start(ctx, "models.AddAction")
	defer span.End()
	action := Action{
		SceneID:       sceneID,
		ActionType:    actionType,
		ChangedColumn: changedColumn,
		NewValue:      newValue,
	}

	action.Save(ctx)
}
