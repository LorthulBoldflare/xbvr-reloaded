package api

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"
)

type RequestEditExtRefLink struct {
	ID                  uint      `json:"id"`
	ExternalReferenceID uint      `json:"external_reference_id"`
	ExternalSource      string    `json:"external_source"`
	ExternalId          string    `json:"external_id"`
	MatchType           int       `json:"match_type"`
	InternalTable       string    `json:"internal_table"`
	InternalDbId        uint      `json:"internal_db_id"`
	InternalNameId      string    `json:"internal_name_id"`
	DeleteDate          time.Time `json:"delete_date"`
}

type ExternalReference struct{}

func (i ExternalReference) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.GET("/stashdb/apply_scene_rules", i.stashSceneApplyRules)
	r.GET("/stashdb/match_akas", i.matchAkaPerformers)
	r.GET("/stashdb/update_performer_data", i.stashDbUpdateData)
	r.GET("/stashdb/run_all", i.stashRunAll)
	r.GET("/stashdb/refresh_performer/:performerid", i.refreshStashPerformer)
	r.GET("/stashdb/link2scene/:scene-id/:stashdb-id", i.linkScene2Stashdb)
	r.GET("/stashdb/search/:scene-id", i.searchForStashdbScene)
	r.GET("/stashdb/link2actor/:actor-id/:stashdb-id", i.linkActor2Stashdb)
	r.GET("/stashdb/searchactor/:actor-id", i.searchForStashdbActor)
	r.GET("/generic/scrape_all", i.genericActorScraper)
	r.GET("/generic/scrape_by_site/:site-id", i.genericActorScraperBySite)
	r.POST("/generic/scrape_single", i.genericSingleActorScraper)
	r.POST("/edit_link", i.editExtRefLink)
	r.DELETE("/delete_extref", i.deleteExtRefLink)
	r.DELETE("/delete_extref_source", i.deleteExtRefSource)
	r.DELETE("/delete_extref_source_links/all", i.deleteExtRefSourceLinks)
	r.DELETE("/delete_extref_source_links/keep_manual", i.deleteExtRefSourceLinksKeepManualMatches)
}

func (i ExternalReference) editExtRefLink(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.editExtRefLink")
	defer span.End()
	var r RequestEditExtRefLink
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var extreflink models.ExternalReferenceLink
	if r.ID > 0 {
		// load the link itself, not its parent external reference —
		// previously this left extreflink zero-valued, so Save() created a
		// duplicate link instead of editing the existing one
		commonDb, _ := models.GetCommonDB(ctx)
		extreflink, _ = gorm.G[models.ExternalReferenceLink](commonDb).Where("id = ?", r.ID).First(ctx)
		if extreflink.ID == 0 {
			c.String(http.StatusNotFound, "external reference link not found")
			return
		}
	} else {
		extreflink.FindByExternaID(ctx, r.ExternalSource, r.ExternalId)
	}
	extreflink.InternalTable = r.InternalTable
	extreflink.InternalDbId = r.InternalDbId
	extreflink.InternalNameId = r.InternalNameId
	extreflink.MatchType = r.MatchType
	extreflink.Save(ctx)
	c.JSON(http.StatusOK, extreflink)
}
func (i ExternalReference) deleteExtRefLink(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.deleteExtRefLink")
	defer span.End()
	// delete a single external_reference_link
	var r RequestEditExtRefLink
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	var extreflink models.ExternalReferenceLink
	if r.ID > 0 {
		commonDb, _ := models.GetCommonDB(ctx)
		extreflink, _ = gorm.G[models.ExternalReferenceLink](commonDb).Where("id = ?", r.ID).First(ctx)
		if extreflink.ID == 0 {
			c.String(http.StatusNotFound, "external reference link not found")
			return
		}
	} else {
		extreflink.FindByExternaID(ctx, r.ExternalSource, r.ExternalId)
	}
	// delete only the link; the parent external_reference may be referenced
	// by other links
	extreflink.Delete(ctx)
	c.JSON(http.StatusOK, nil)
}
func (i ExternalReference) deleteExtRefSource(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.deleteExtRefSource")
	defer span.End()
	// deletes all external_reference_links and external_references for a source
	var r RequestEditExtRefLink
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}
	commonDb, _ := models.GetCommonDB(ctx)

	commonDb.Where("external_source = ?", r.ExternalSource).Delete(models.ExternalReferenceLink{})
	commonDb.Where("external_source = ?", r.ExternalSource).Delete(models.ExternalReference{})

	c.JSON(http.StatusOK, nil)
}
func (i ExternalReference) deleteExtRefSourceLinks(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.deleteExtRefSourceLinks")
	defer span.End()
	// deletes external_reference_links for a source
	var r RequestEditExtRefLink
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}
	commonDb, _ := models.GetCommonDB(ctx)
	commonDb.Where("external_source like ?", r.ExternalSource).Delete(models.ExternalReferenceLink{})

	c.JSON(http.StatusOK, nil)
}
func (i ExternalReference) deleteExtRefSourceLinksKeepManualMatches(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.deleteExtRefSourceLinksKeepManualMatches")
	defer span.End()
	// deletes external_reference_links for a source, but keeps links the user has manually set, ie match_type = 99999
	var r RequestEditExtRefLink
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}
	db, _ := models.GetDB(ctx)

	if r.DeleteDate.IsZero() {
		db.Where("external_source like ? and match_type not in (99999, -1)", r.ExternalSource).Delete(models.ExternalReferenceLink{})
	} else {
		// Fetch records to delete
		var recordsToDelete []models.ExternalReferenceLink
		db.Joins("JOIN external_references ON external_reference_links.external_reference_id = external_references.id").
			Where("external_reference_links.external_source LIKE ? AND match_type NOT IN (99999, -1) AND external_references.external_date >= ?", r.ExternalSource, r.DeleteDate).
			Find(&recordsToDelete)
		for _, record := range recordsToDelete {
			gorm.G[models.ExternalReferenceLink](db).Where("id = ?", record.ID).Delete(ctx)
		}

	}

	c.JSON(http.StatusOK, nil)
}
