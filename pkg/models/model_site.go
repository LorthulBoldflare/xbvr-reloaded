package models

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/avast/retry-go/v4"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Site struct {
	ID             string    `gorm:"primaryKey" json:"id" xbvrbackup:"-"`
	Name           string    `json:"name"  xbvrbackup:"name"`
	AvatarURL      string    `json:"avatar_url" xbvrbackup:"-"`
	IsBuiltin      bool      `json:"is_builtin" xbvrbackup:"-"`
	IsEnabled      bool      `json:"is_enabled" xbvrbackup:"is_enabled"`
	LastUpdate     time.Time `json:"last_update" xbvrbackup:"-"`
	Subscribed     bool      `json:"subscribed" xbvrbackup:"subscribed"`
	HasScraper     bool      `gorm:"-" json:"has_scraper" xbvrbackup:"-"`
	LimitScraping  bool      `json:"limit_scraping" xbvrbackup:"limit_scraping"`
	MasterSiteID   string    `json:"master_site_id" xbvrbackup:"master_site_id"`
	MatchingParams string    `json:"matching_params" gorm:"size:1000" xbvrbackup:"matching_params"`
	ScrapeStash    bool      `json:"scrape_stash" xbvrbackup:"scrape_stash"`
	SceneCount     int       `gorm:"-" json:"scene_count" xbvrbackup:"-"`
}

func (i *Site) Save(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Site.Save")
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
			if i.ID == "" {
				return gorm.G[Site](db).Create(ctx, i)
			}
			// String primary key is an update/create-absent (v1 Save semantics).
			rows, err := gorm.G[Site](db).Select("*").Where("id = ?", i.ID).Updates(ctx, *i)
			if err != nil {
				return err
			}
			if rows == 0 {
				// Row absent, or present-but-unchanged (MySQL reports 0 rows for
				// a no-op update without clientFoundRows). Upsert so both cases
				// succeed without a duplicate-key error.
				return gorm.G[Site](db, clause.OnConflict{UpdateAll: true}).Create(ctx, i)
			}
			return nil
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		FatalExit(ctx, 1)
	}

	return nil
}

func (i *Site) GetIfExist(ctx context.Context, id string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "models.Site.GetIfExist")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := GetDB(ctx)

	got, err := gorm.G[Site](db).Where("id = ?", id).First(ctx)
	if err == nil {
		*i = got
	}
	return err
}

func InitSites(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.InitSites")
	defer span.End()
	db, _ := GetDB(ctx)

	scrapers := GetScrapers(ctx)
	for i := range scrapers {
		if !strings.HasSuffix(scrapers[i].ID, "-single_scene") {
			var st Site
			got, err := gorm.G[Site](db).Where("id = ?", scrapers[i].ID).First(ctx)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				st.ID = scrapers[i].ID
			} else if err == nil {
				st = got
			}
			st.Name = scrapers[i].Name
			st.AvatarURL = scrapers[i].AvatarURL
			st.IsBuiltin = true
			st.MasterSiteID = scrapers[i].MasterSiteId
			st.Save(ctx)
		}
	}
}
