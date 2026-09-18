package scrape

import (
	"strings"
	"testing"

	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
)

func TestScraperIDsAreUnique(t *testing.T) {
	seen := map[string]string{}
	for _, scraper := range models.GetScrapers(t.Context()) {
		if previous, duplicate := seen[scraper.ID]; duplicate {
			t.Errorf("duplicate scraper ID %q registered by both %q and %q", scraper.ID, previous, scraper.Name)
			continue
		}
		seen[scraper.ID] = scraper.Name
	}
}

func TestScraperFieldsArePopulated(t *testing.T) {
	scrapers := models.GetScrapers(t.Context())
	if len(scrapers) == 0 {
		t.Fatal("no scrapers registered")
	}
	for _, scraper := range scrapers {
		if scraper.ID == "" {
			t.Errorf("scraper %q has an empty ID", scraper.Name)
		}
		if scraper.Name == "" {
			t.Errorf("scraper %q has an empty name", scraper.ID)
		}
		if scraper.Domain == "" {
			t.Errorf("scraper %q has an empty domain", scraper.ID)
		}
		if scraper.Scrape == nil {
			t.Errorf("scraper %q has a nil scrape function", scraper.ID)
		}
	}
}

func TestScraperDomainsReduceToCoreDomain(t *testing.T) {
	for _, scraper := range models.GetScrapers(t.Context()) {
		if scraper.Domain == "" {
			continue
		}
		core := GetCoreDomain(t.Context(), scraper.Domain)
		if core == "" {
			t.Errorf("scraper %q: domain %q reduced to an empty core domain", scraper.ID, scraper.Domain)
		}
		if strings.Contains(core, "/") {
			t.Errorf("scraper %q: core domain %q contains a path separator", scraper.ID, core)
		}
	}
}

func TestOfficialScraperListIsFullyRegistered(t *testing.T) {
	var list config.ScraperList
	if err := list.Load(t.Context()); err != nil {
		t.Fatalf("loading scraper list: %v", err)
	}

	registered := map[string]bool{}
	for _, scraper := range models.GetScrapers(t.Context()) {
		registered[scraper.ID] = true
	}

	families := map[string][]config.ScraperConfig{
		"povr":    list.XbvrScrapers.PovrScrapers,
		"slr":     list.XbvrScrapers.SlrScrapers,
		"stashdb": list.XbvrScrapers.StashDbScrapers,
		"realvr":  list.XbvrScrapers.RealVRScrapers,
		"vrporn":  list.XbvrScrapers.VrpornScrapers,
		"vrphub":  list.XbvrScrapers.VrphubScrapers,
	}

	checked := 0
	for family, entries := range families {
		checked += len(entries)
		missing := 0
		for _, entry := range entries {
			if entry.ID == "" {
				t.Errorf("family %q: entry with URL %q has no ID", family, entry.URL)
				continue
			}
			if !registered[entry.ID] {
				missing++
				if missing <= 5 {
					t.Errorf("family %q: scraper entry %q is not registered", family, entry.ID)
				}
			}
		}
		if missing > 5 {
			t.Errorf("family %q: %d entries total are not registered", family, missing)
		}
	}

	if checked == 0 {
		t.Fatal("no embedded scraper entries were checked")
	}
}

func TestScraperUserAgentAvoidsBlockedFingerprint(t *testing.T) {
	if strings.Contains(UserAgent, "Chrome/73.0.3683.103") {
		t.Fatal("scraper User-Agent still contains the blocklisted Chrome fingerprint")
	}
	if !strings.Contains(UserAgent, "Chrome/150.0.0.0") {
		t.Fatalf("scraper User-Agent does not contain the upstream Chrome version: %q", UserAgent)
	}
}

func TestVirtualRealFilenamesUseURLSlug(t *testing.T) {
	filenames := virtualRealFilenames("VirtualRealPorn", "VRP", "sample-slug")
	if len(filenames) != 25 {
		t.Fatalf("got %d filename patterns, want 25", len(filenames))
	}
	for _, filename := range filenames {
		if !strings.Contains(filename, "sample-slug") {
			t.Errorf("filename %q does not contain the scene URL slug", filename)
		}
	}
}
