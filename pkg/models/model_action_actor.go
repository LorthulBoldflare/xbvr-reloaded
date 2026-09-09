package models

import (
	"context"
	"log/slog"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/avast/retry-go/v4"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type ActionActor struct {
	ID        uint      `gorm:"primaryKey" json:"id"  xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`

	ActorID       uint   `json:"actor_id" xbvrbackup:"-"`
	ActionType    string `json:"action_type" xbvrbackup:"action_type"`
	Source        string `json:"source" xbvrbackup:"source"`
	ChangedColumn string `json:"changed_column" xbvrbackup:"changed_column"`
	NewValue      string `json:"new_value" gorm:"type:text" xbvrbackup:"new_value"`
}

func (a *ActionActor) GetIfExist(ctx context.Context, id uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.ActionActor.GetIfExist")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	got, err := gorm.G[ActionActor](db).Where("id = ?", id).First(ctx)
	if err == nil {
		*a = got
	}
	return err
}

func (a *ActionActor) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.ActionActor.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			return saveGeneric(ctx, db, a, a.ID)
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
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

	// NOTE: the original used db.Find (not the built-up tx), so the where
	// clauses were effectively dead; the query returned every action row.
	results, _ := gorm.G[ActionActor](db).Find(ctx)
	return results
}
