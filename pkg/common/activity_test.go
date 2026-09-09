package common

import (
	"reflect"
	"testing"
)

func TestActivitySnapshot(t *testing.T) {
	origRunning := activityState.runningScrapers
	origLastScrape := activityState.lastScrapeMessage
	origLastRescan := activityState.lastRescanMessage
	t.Cleanup(func() {
		activityState.runningScrapers = origRunning
		activityState.lastScrapeMessage = origLastScrape
		activityState.lastRescanMessage = origLastRescan
	})

	ClearRunningScrapers()
	RecordScrapeMessage("Scraping slr")
	RecordRescanMessage("Start scanning volumes")
	MarkScraperRunning("slr")
	MarkScraperRunning("vrporn")

	running, lastScrape, lastRescan := SnapshotActivity()
	if !reflect.DeepEqual(running, []string{"slr", "vrporn"}) {
		t.Errorf("running = %v, want sorted [slr vrporn]", running)
	}
	if lastScrape != "Scraping slr" || lastRescan != "Start scanning volumes" {
		t.Errorf("messages: scrape=%q rescan=%q", lastScrape, lastRescan)
	}

	MarkScraperDone("slr")
	running, _, _ = SnapshotActivity()
	if !reflect.DeepEqual(running, []string{"vrporn"}) {
		t.Errorf("after done running = %v, want [vrporn]", running)
	}
}
