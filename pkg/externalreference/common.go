package externalreference

import (
	"context"
	"time"

	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"
)

// check if the field was modified by the user, if so don't change it
func CheckAndSetStringActorField(ctx context.Context, actor_field *string, fieldName string, newValue string, actor_id uint) bool {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.CheckAndSetStringActorField")
	defer span.End()
	if *actor_field == newValue {
		return false
	}
	if *actor_field == "" {
		*actor_field = newValue
		return true
	}

	// check if the field was modified by the user, if so don't change it
	db, _ := models.GetDB(ctx)
	var action models.ActionActor
	action, _ = gorm.G[models.ActionActor](db).Where("source = 'edit_actor' and actor_id = ? and changed_column = ?", actor_id, fieldName).Order("ID desc").First(ctx)
	if action.NewValue != "" && action.NewValue != "0" {
		return false
	}

	*actor_field = newValue
	return true
}

// check if the field was modified by the user, if so don't change it
func CheckAndSetIntActorField(ctx context.Context, actor_field *int, fieldName string, newValue int, actor_id uint) bool {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.CheckAndSetIntActorField")
	defer span.End()
	if *actor_field == newValue {
		return false
	}
	if *actor_field == 0 {
		*actor_field = newValue
		return true
	}

	// check if the field was modified by the user, if so don't change it
	db, _ := models.GetDB(ctx)
	var action models.ActionActor
	action, _ = gorm.G[models.ActionActor](db).Where("source = 'edit_actor' and actor_id = ? and changed_column = ?", actor_id, fieldName).Order("ID desc").First(ctx)
	if action.NewValue != "" && action.NewValue != "0" {
		return false
	}

	*actor_field = newValue
	return true
}

// check if the field was modified by the user, if so don't change it
func CheckAndSetDateActorField(ctx context.Context, actor_field *time.Time, fieldName string, newValue string, actor_id uint) bool {
	ctx, span := XBVRTrace.Start(ctx, "externalreference.CheckAndSetDateActorField")
	defer span.End()
	bd, err := time.Parse("2006-01-02", newValue)
	if err != nil {
		return false
	}
	if bd.Equal(*actor_field) {
		return false
	}
	if actor_field.IsZero() {
		*actor_field = bd
		return true
	}

	// check if the field was modified by the user, if so don't change it
	db, _ := models.GetDB(ctx)
	var action models.ActionActor
	action, _ = gorm.G[models.ActionActor](db).Where("source = 'edit_actor' and actor_id = ? and changed_column = ?", actor_id, fieldName).Order("ID desc").First(ctx)
	if action.NewValue != "" && action.NewValue != "0001-01-01T00:00:00Z" {
		return false
	}

	*actor_field = bd
	return true
}
