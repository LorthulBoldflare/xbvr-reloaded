package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"

	"github.com/xbapps/xbvr/pkg/scrape"
)

func ScrapeActors(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActors")
	defer span.End()
	scrape.GenericActorScrapers(ctx)
}
func ScrapeActor(ctx context.Context, actorId uint, url string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActor")
	defer span.End()
	scrape.GenericSingleActorScraper(ctx, actorId, url)
}
func ScrapeActorBySite(ctx context.Context, site string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActorBySite")
	defer span.End()
	scrape.GenericActorScrapersBySite(ctx, site)
}
