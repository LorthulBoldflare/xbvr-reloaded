package models

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/avast/retry-go/v4"
)

type Site struct {
	ID             string    `gorm:"primary_key" json:"id" xbvrbackup:"-"`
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

func (i *Site) Save(ctx context.Context) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Site.Save")
	defer span.End()
	db, _ := GetDB(ctx)

	var err error = retry.Do(
		func() error {
			err := db.Save(&i).Error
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

func (i *Site) GetIfExist(ctx context.Context, id string) error {
	ctx, span := XBVRTrace.Start(ctx, "models.Site.GetIfExist")
	defer span.End()
	db, _ := GetDB(ctx)

	return db.Where(&Site{ID: id}).First(i).Error
}

func InitSites(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.InitSites")
	defer span.End()
	db, _ := GetDB(ctx)

	scrapers := GetScrapers(ctx)
	for i := range scrapers {
		if !strings.HasSuffix(scrapers[i].ID, "-single_scene") {
			var st Site
			db.Where(&Site{ID: scrapers[i].ID}).FirstOrCreate(&st)
			st.Name = scrapers[i].Name
			st.AvatarURL = scrapers[i].AvatarURL
			st.IsBuiltin = true
			st.MasterSiteID = scrapers[i].MasterSiteId
			st.Save(ctx)
		}
	}
}
