package models

import (
	"context"
	"log/slog"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"

	"github.com/avast/retry-go/v4"
	"go.opentelemetry.io/otel/codes"
)

// Playlist data model
type Playlist struct {
	ID        uint      `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"-"`

	Name         string `json:"name" xbvrbackup:"name"`
	Ordering     int    `json:"ordering" xbvrbackup:"ordering"`
	IsSystem     bool   `json:"is_system" xbvrbackup:"is_system"`
	IsDeoEnabled bool   `json:"is_deo_enabled" xbvrbackup:"is_deo_enabled"`
	IsSmart      bool   `json:"is_smart" xbvrbackup:"is_smart"`
	PlaylistType string `json:"playlist_type" xbvrbackup:"playlist_type"`
	SearchParams string `json:"search_params" gorm:"type:text" xbvrbackup:"search_params"`
}

func (o *Playlist) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Playlist.Save")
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
