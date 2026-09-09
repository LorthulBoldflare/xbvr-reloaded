package models

import (
	"context"
	"log/slog"

	"github.com/avast/retry-go/v4"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type KV struct {
	Key   string `json:"key" gorm:"primaryKey"`
	Value string `json:"value" gorm:"type:text"`
}

func (o *KV) Save(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.KV.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			if o.Key == "" {
				return gorm.G[KV](db).Create(ctx, o)
			}
			// Key is the primary key and is set: full-row update (v1 Save
			// semantics), creating the row if it does not exist yet.
			rows, err := gorm.G[KV](db).Select("*").Where("`key` = ?", o.Key).Updates(ctx, *o)
			if err != nil {
				return err
			}
			if rows == 0 {
				// Row absent, or present-but-unchanged (MySQL reports 0 rows for
				// a no-op update without clientFoundRows). Upsert so both cases
				// succeed without a duplicate-key error.
				return gorm.G[KV](db, clause.OnConflict{UpdateAll: true}).Create(ctx, o)
			}
			return nil
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}
}

func (o *KV) Delete(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.KV.Delete")
	defer span.End()
	db, _ := GetDB(ctx)
	gorm.G[KV](db).Where("`key` = ?", o.Key).Delete(ctx)
}
