package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"

	"github.com/avast/retry-go/v4"
)

type KV struct {
	Key   string `json:"key" gorm:"primary_key"`
	Value string `json:"value" sql:"type:text;"`
}

func (o *KV) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.KV.Save")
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

func (o *KV) Delete(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.KV.Delete")
	defer span.End()
	db, _ := GetDB(ctx)
	db.Delete(&o)
}
