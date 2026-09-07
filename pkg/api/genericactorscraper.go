package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/emicklei/go-restful/v3"

	"github.com/xbapps/xbvr/pkg/tasks"
)

type RequestActorScrape struct {
	ActorId int    `json:"id"`
	URL     string `json:"url"`
}

func (i ExternalReference) genericActorScraper(req *restful.Request, resp *restful.Response) {
	go tasks.ScrapeActors(context.Background()) // TODO: Get from req.Request.Context()
}

func (i ExternalReference) genericSingleActorScraper(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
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
	siteId := req.PathParameter("site-id")
	go tasks.ScrapeActorBySite(context.Background(), siteId) // TODO: Get from req.Request.Context()
}
