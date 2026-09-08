package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"
	"time"

	"github.com/avast/retry-go/v4"
)

type ActionActor struct {
	ID        uint      `gorm:"primary_key" json:"id"  xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`

	ActorID       uint   `json:"actor_id" xbvrbackup:"-"`
	ActionType    string `json:"action_type" xbvrbackup:"action_type"`
	Source        string `json:"source" xbvrbackup:"source"`
	ChangedColumn string `json:"changed_column" xbvrbackup:"changed_column"`
	NewValue      string `json:"new_value" sql:"type:text;" xbvrbackup:"new_value"`
}

func (a *ActionActor) GetIfExist(ctx context.Context, id uint) error {
	ctx, span := XBVRTrace.Start(ctx, "models.ActionActor.GetIfExist")
	defer span.End()
	db, _ := GetDB(ctx)

	return db.Where(&ActionActor{ID: id}).First(a).Error
}

func (a *ActionActor) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.ActionActor.Save")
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

func AddActionActor(ctx context.Context, actorId uint, source string, actionType string, changedColumn string, newValue string) {
	ctx, span := XBVRTrace.Start(ctx, "models.AddActionActor")
	defer span.End()
	action := ActionActor{
		ActorID:       actorId,
		Source:        source,
		ActionType:    actionType,
		ChangedColumn: changedColumn,
		NewValue:      newValue,
	}

	action.Save(ctx)
}

func Find(ctx context.Context, actorName string, actionType string, source string, changed_column string, newValue string) []ActionActor {
	ctx, span := XBVRTrace.Start(ctx, "models.Find")
	defer span.End()
	db, _ := GetDB(ctx)

	tx := db.Model(&ActionActor{})
	if actorName != "" {
		tx.Where("actor_name = ?", actorName)
	}
	if actionType != "" {
		tx.Where("action_type = ?", actionType)
	}
	if source != "" {
		tx.Where("source = ?", source)
	}
	if changed_column != "" {
		tx.Where("changed_column = ?", changed_column)
	}
	if newValue != "" {
		tx.Where("new_value = ?", newValue)
	}
	var results []ActionActor
	db.Find(&results)
	return results
}
