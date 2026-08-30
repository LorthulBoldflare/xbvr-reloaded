package tasks

import (
	"context"

	"github.com/xbapps/xbvr/pkg/scrape"
)

func ScrapeActors(ctx context.Context) {
	scrape.GenericActorScrapers(ctx)
}
func ScrapeActor(ctx context.Context, actorId uint, url string) {
	scrape.GenericSingleActorScraper(ctx, actorId, url)
}
func ScrapeActorBySite(ctx context.Context, site string) {
	scrape.GenericActorScrapersBySite(ctx, site)
}
