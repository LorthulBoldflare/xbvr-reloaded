package common

import (
	"sort"
	"sync"
)

// activity tracks the live scrape/rescan task state that the Web UI used to
// receive over the websocket "service.log" topic. It is a small in-memory
// snapshot polled via GET /api/state/activity, so running scrapers and the
// most recent scrape/rescan status line remain visible without a push channel.
type activity struct {
	mu                sync.RWMutex
	runningScrapers   map[string]bool
	lastScrapeMessage string
	lastRescanMessage string
}

var activityState = &activity{runningScrapers: map[string]bool{}}

// RecordScrapeMessage stores the most recent scrape status line.
func RecordScrapeMessage(msg string) {
	activityState.mu.Lock()
	activityState.lastScrapeMessage = msg
	activityState.mu.Unlock()
}

// RecordRescanMessage stores the most recent rescan status line.
func RecordRescanMessage(msg string) {
	activityState.mu.Lock()
	activityState.lastRescanMessage = msg
	activityState.mu.Unlock()
}

// MarkScraperRunning records that a scraper (by scraper ID) has started.
func MarkScraperRunning(id string) {
	activityState.mu.Lock()
	activityState.runningScrapers[id] = true
	activityState.mu.Unlock()
}

// MarkScraperDone removes a scraper from the running set.
func MarkScraperDone(id string) {
	activityState.mu.Lock()
	delete(activityState.runningScrapers, id)
	activityState.mu.Unlock()
}

// ClearRunningScrapers empties the running set (used when a scrape job fully
// completes).
func ClearRunningScrapers() {
	activityState.mu.Lock()
	activityState.runningScrapers = map[string]bool{}
	activityState.mu.Unlock()
}

// SnapshotActivity returns the current activity state: the running scraper IDs
// (sorted), the last scrape message, and the last rescan message.
func SnapshotActivity() (running []string, lastScrape string, lastRescan string) {
	activityState.mu.RLock()
	defer activityState.mu.RUnlock()
	running = make([]string, 0, len(activityState.runningScrapers))
	for id := range activityState.runningScrapers {
		running = append(running, id)
	}
	sort.Strings(running)
	return running, activityState.lastScrapeMessage, activityState.lastRescanMessage
}
