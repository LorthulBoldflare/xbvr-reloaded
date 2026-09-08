package models

import (
	"context"
	"log/slog"
	"os"

	"github.com/avast/retry-go/v4"
	"gorm.io/gorm"
	. "github.com/xbapps/xbvr/pkg/otel"
)

type Action struct {
	ID uint `gorm:"primaryKey" json:"id"  xbvrbackup:"-"`

	SceneID       string `json:"scene_id" xbvrbackup:"scene_id"`
	ActionType    string `json:"action_type" xbvrbackup:"action_type"`
	ChangedColumn string `json:"changed_column" xbvrbackup:"changed_column"`
	NewValue      string `json:"new_value" gorm:"type:text" xbvrbackup:"new_value"`
}

func (a *Action) GetIfExist(ctx context.Context, id uint) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Action.GetIfExist")
	defer span.End()
	db, _ := GetDB(ctx)

	got, err := gorm.G[Action](db).Where("id = ?", id).First(ctx)
	if err == nil {
		*a = got
	}
	return err
}

func (a *Action) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.Action.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			return saveGeneric(ctx, db, a, a.ID)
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
