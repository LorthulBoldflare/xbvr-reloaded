package api

import (
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/tasks"
)

type RequestActorScrape struct {
	ActorId int    `json:"id"`
	URL     string `json:"url"`
}

func (i ExternalReference) genericActorScraper(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericActorScraper")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.ExternalReference.genericActorScraper.worker")
		defer span.End()
		tasks.ScrapeActors(ctx) // detached background job; see trace attribution policy
	}()
}

func (i ExternalReference) genericSingleActorScraper(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericSingleActorScraper")
	defer span.End()
	var r RequestActorScrape
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	tasks.ScrapeActor(ctx, uint(r.ActorId), r.URL)
	c.Status(http.StatusOK)
}

func (i ExternalReference) genericActorScraperBySite(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericActorScraperBySite")
	defer span.End()
	siteId := c.Param("site-id")
	go func() {
		ctx, span := DetachedSpan(ctx, "api.ExternalReference.genericActorScraperBySite.worker")
		defer span.End()
		tasks.ScrapeActorBySite(ctx, siteId) // detached background job; see trace attribution policy
	}()
}
