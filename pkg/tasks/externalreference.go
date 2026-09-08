package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"

	"github.com/xbapps/xbvr/pkg/scrape"
	"go.opentelemetry.io/otel/metric"
)

var (
	scrapeActorsRunsCounter, _ = Meter().Int64Counter("xbvr.tasks.scrape_actors.runs", metric.WithDescription("Number of bulk actor scrape runs"))
	scrapeActorRunsCounter, _  = Meter().Int64Counter("xbvr.tasks.scrape_actor.runs", metric.WithDescription("Number of single actor scrapes"))
)

func ScrapeActors(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActors")
	defer span.End()
	scrapeActorsRunsCounter.Add(ctx, 1)
	scrape.GenericActorScrapers(ctx)
}
func ScrapeActor(ctx context.Context, actorId uint, url string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActor")
	defer span.End()
	scrapeActorRunsCounter.Add(ctx, 1)
	scrape.GenericSingleActorScraper(ctx, actorId, url)
}
func ScrapeActorBySite(ctx context.Context, site string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeActorBySite")
	defer span.End()
	scrape.GenericActorScrapersBySite(ctx, site)
}
