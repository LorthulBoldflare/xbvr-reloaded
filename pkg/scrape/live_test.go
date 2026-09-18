//go:build scrapelive

package scrape

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/xbapps/xbvr/pkg/models"
)

// Live scraper smoke tests are opt-in because they make real requests. Targets
// stay outside the repository so scene and performer data is never committed.
//
// Run with:
//
//	XBVR_SCRAPE_TARGETS=/absolute/path/to/targets.json \
//	  go test -tags=scrapelive ./pkg/scrape -run TestLiveScrape -v
//
// Target format:
//
//	[{"scraper":"virtualrealporn","url":"https://example/scene"}]
type liveTarget struct {
	Scraper     string `json:"scraper"`
	URL         string `json:"url"`
	SkipSiteID  bool   `json:"skipSiteID"`
	SkipCast    bool   `json:"skipCast"`
	SkipTags    bool   `json:"skipTags"`
	SkipCover   bool   `json:"skipCover"`
	SkipRelease bool   `json:"skipRelease"`
}

const liveScrapeTimeout = 3 * time.Minute

func loadLiveTargets(t *testing.T) []liveTarget {
	t.Helper()
	filename := os.Getenv("XBVR_SCRAPE_TARGETS")
	if filename == "" {
		t.Skip("XBVR_SCRAPE_TARGETS is not set")
	}
	raw, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("reading live scraper targets: %v", err)
	}
	var targets []liveTarget
	if err := json.Unmarshal(raw, &targets); err != nil {
		t.Fatalf("parsing live scraper targets: %v", err)
	}
	if len(targets) == 0 {
		t.Fatal("live scraper targets file is empty")
	}
	return targets
}

func findLiveScraper(t *testing.T, id string) models.Scraper {
	t.Helper()
	for _, scraper := range models.GetScrapers(t.Context()) {
		if scraper.ID == id {
			return scraper
		}
	}
	t.Fatalf("no scraper registered with ID %q", id)
	return models.Scraper{}
}

func runLiveScraperOnce(t *testing.T, scraper models.Scraper, targetURL string) []models.ScrapedScene {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), liveScrapeTimeout)
	defer cancel()

	out := make(chan models.ScrapedScene)
	errCh := make(chan error, 1)
	var scenes []models.ScrapedScene
	var wg models.ScrapeWG
	wg.Add(1)

	go func(ctx context.Context) {
		errCh <- scraper.Scrape(ctx, &wg, false, nil, out, targetURL, "", true)
	}(ctx)

	for {
		select {
		case scene := <-out:
			scenes = append(scenes, scene)
		case err := <-errCh:
			if err != nil {
				t.Fatalf("scraper %q returned an error: %v", scraper.ID, err)
			}
			return scenes
		case <-ctx.Done():
			t.Fatalf("scraper %q timed out after %s", scraper.ID, liveScrapeTimeout)
		}
	}
}

func TestLiveScrape(t *testing.T) {
	for _, target := range loadLiveTargets(t) {
		t.Run(target.Scraper, func(t *testing.T) {
			scraper := findLiveScraper(t, target.Scraper)
			scenes := runLiveScraperOnce(t, scraper, target.URL)
			if len(scenes) == 0 {
				t.Fatalf("scraper %q emitted no scenes", scraper.ID)
			}
			scene := scenes[0]
			if scene.SceneID == "" {
				t.Error("SceneID is empty")
			}
			if !target.SkipSiteID && scene.SiteID == "" {
				t.Error("SiteID is empty")
			}
			if scene.Title == "" || scene.HomepageURL == "" {
				t.Error("title or homepage URL is empty")
			}
			if len(scene.Filenames) == 0 {
				t.Error("Filenames is empty")
			}
			if scene.Duration <= 0 || scene.Duration > 600 {
				t.Errorf("duration %d minutes is implausible", scene.Duration)
			}
			if !target.SkipRelease && scene.Released == "" {
				t.Error("Released is empty")
			}
			if !target.SkipCover && len(scene.Covers) == 0 {
				t.Error("Covers is empty")
			}
			if !target.SkipTags && len(scene.Tags) == 0 {
				t.Error("Tags is empty")
			}
			if !target.SkipCast {
				if len(scene.Cast) == 0 {
					t.Error("Cast is empty")
				}
				for _, name := range scene.Cast {
					if _, ok := scene.ActorDetails[name]; !ok {
						t.Errorf("cast member has no matching ActorDetails entry")
					}
				}
			}
		})
	}
}
