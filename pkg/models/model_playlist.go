package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"
	"time"

	"github.com/avast/retry-go/v4"
)

// Playlist data model
type Playlist struct {
	ID        uint      `gorm:"primary_key" json:"id" xbvrbackup:"-"`
	CreatedAt time.Time `json:"-" xbvrbackup:"-"`
	UpdatedAt time.Time `json:"-" xbvrbackup:"-"`

	Name         string `json:"name" xbvrbackup:"name"`
	Ordering     int    `json:"ordering" xbvrbackup:"ordering"`
	IsSystem     bool   `json:"is_system" xbvrbackup:"is_system"`
	IsDeoEnabled bool   `json:"is_deo_enabled" xbvrbackup:"is_deo_enabled"`
	IsSmart      bool   `json:"is_smart" xbvrbackup:"is_smart"`
	PlaylistType string `json:"playlist_type" xbvrbackup:"playlist_type"`
	SearchParams string `json:"search_params" sql:"type:text;" xbvrbackup:"search_params"`
}

func (o *Playlist) Save(ctx context.Context) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Playlist.Save")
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

	return nil
}
