package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/emicklei/go-restful/v3"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/tasks"
)

type RequestActorScrape struct {
	ActorId int    `json:"id"`
	URL     string `json:"url"`
}

func (i ExternalReference) genericActorScraper(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericActorScraper")
	defer span.End()
	go tasks.ScrapeActors(context.Background()) // detached background job; see trace attribution policy
}

func (i ExternalReference) genericSingleActorScraper(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericSingleActorScraper")
	defer span.End()
	var r RequestActorScrape
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	tasks.ScrapeActor(ctx, uint(r.ActorId), r.URL)
	resp.WriteHeader(http.StatusOK)
}

func (i ExternalReference) genericActorScraperBySite(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ExternalReference.genericActorScraperBySite")
	defer span.End()
	siteId := req.PathParameter("site-id")
	go tasks.ScrapeActorBySite(context.Background(), siteId) // detached background job; see trace attribution policy
}
