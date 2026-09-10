package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-test/deep"
	jsoniter "github.com/json-iterator/go"
	"github.com/markphelps/optional"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/externalreference"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/scrape"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

var (
	scrapeRunsCounter, _    = Meter().Int64Counter("xbvr.tasks.scrape.runs", metric.WithDescription("Number of scene scrape runs"))
	scrapedScenesCounter, _ = Meter().Int64Counter("xbvr.tasks.scraped_scenes", metric.WithDescription("Number of new scenes scraped"))
	scrapeDuration, _       = Meter().Float64Histogram("xbvr.tasks.scrape.duration_seconds", metric.WithDescription("Duration of a scene scrape run in seconds"))
)

type ContentBundle struct {
	Timestamp     time.Time             `json:"timestamp"`
	BundleVersion string                `json:"bundleVersion"`
	Scenes        []models.ScrapedScene `json:"scenes"`
}

type ScraperStatus struct {
	ID        string `json:"id"`
	Completed bool   `json:"completed"`
}

type BackupFileLink struct {
	SceneID string        `xbvrbackup:"scene_id"`
	Files   []models.File `xbvrbackup:"files"`
}
type BackupSceneHistory struct {
	SceneID string           `xbvrbackup:"scene_id"`
	History []models.History `xbvrbackup:"history"`
}
type BackupSceneCuepoint struct {
	SceneID   string                 `xbvrbackup:"scene_id"`
	Cuepoints []models.SceneCuepoint `xbvrbackup:"cuepoints"`
}
type BackupSceneAction struct {
	SceneID string          `xbvrbackup:"scene_id"`
	Actions []models.Action `xbvrbackup:"actions"`
}
type BackupActionActor struct {
	ActorName    string               `xbvrbackup:"actor_name"`
	ActionActors []models.ActionActor `xbvrbackup:"action_actors"`
}
type BackupContentBundle struct {
	Timestamp          time.Time                  `xbvrbackup:"timestamp"`
	BundleVersion      string                     `xbvrbackup:"bundleVersion"`
	Volumne            []models.Volume            `xbvrbackup:"volumes"`
	Playlists          []models.Playlist          `xbvrbackup:"playlists"`
	Sites              []models.Site              `xbvrbackup:"sites"`
	Scenes             []models.Scene             `xbvrbackup:"scenes"`
	FilesLinks         []BackupFileLink           `xbvrbackup:"sceneFileLinks"`
	Cuepoints          []BackupSceneCuepoint      `xbvrbackup:"sceneCuepoints"`
	History            []BackupSceneHistory       `xbvrbackup:"sceneHistory"`
	Actions            []BackupSceneAction        `xbvrbackup:"actions"`
	Akas               []models.Aka               `xbvrbackup:"akas"`
	TagGroups          []models.TagGroup          `xbvrbackup:"tagGroups"`
	ExternalRefs       []models.ExternalReference `xbvrbackup:"externalReferences"`
	ManualSceneMatches []models.ExternalReference `xbvrbackup:"manualSceneMatches"`
	Actors             []models.Actor             `xbvrbackup:"actors"`
	ActionActors       []BackupActionActor        `xbvrbackup:"actionActors"`
	Kvs                []models.KV                `xbvrbackup:"config"`
}
type RequestRestore struct {
	InclAllSites     bool   `json:"allSites"`
	OfficalSitesOnly bool   `json:"onlyIncludeOfficalSites"`
	InclScenes       bool   `json:"inclScenes"`
	InclFileLinks    bool   `json:"inclLinks"`
	InclCuepoints    bool   `json:"inclCuepoints"`
	InclHistory      bool   `json:"inclHistory"`
	InclPlaylists    bool   `json:"inclPlaylists"`
	InclActorAkas    bool   `json:"inclActorAkas"`
	InclTagGroups    bool   `json:"inclTagGroups"`
	InclVolumes      bool   `json:"inclVolumes"`
	InclSites        bool   `json:"inclSites"`
	InclActions      bool   `json:"inclActions"`
	Overwrite        bool   `json:"overwrite"`
	UploadData       string `json:"uploadData"`
	InclExternalRefs bool   `json:"inclExtRefs"`
	InclActors       bool   `json:"inclActors"`
	InclActorActions bool   `json:"inclActorActions"`
	InclConfig       bool   `json:"inclConfig"`
	ExtRefSubset     string `json:"extRefSubset"`
	BundleUrl        string `json:"bundleUrl"`
	BundlePassword   string `json:"bundlePassword"`
}

// bundleJSON is the shared codec configuration for v2.1 content bundles,
// used by both backup (marshal) and restore (decode/validate) so their
// behavior stays identical.
var bundleJSON = jsoniter.Config{
	EscapeHTML:             true,
	SortMapKeys:            true,
	ValidateJsonRawMessage: true,
	TagKey:                 "xbvrbackup",
}.Froze()

// ValidateBundle decodes bundle JSON and verifies the bundle version,
// returning a descriptive error without touching the database. It mirrors
// the decode logic in RestoreBundle so callers (e.g. the restore API
// handler) can reject malformed bundles synchronously instead of starting
// a partial restore.
func ValidateBundle(ctx context.Context, uploadData string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ValidateBundle")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	if strings.Contains(uploadData, "\"bundleVersion\":\"1\"") {
		var bundleData ContentBundle
		if err := json.Unmarshal([]byte(uploadData), &bundleData); err != nil {
			return fmt.Errorf("unable to decode bundle: %v", err)
		}
		if bundleData.BundleVersion != "1" {
			return fmt.Errorf("bundle file is version %v, version 1 expected", bundleData.BundleVersion)
		}
		return nil
	}

	var bundleData BackupContentBundle
	if err := bundleJSON.UnmarshalFromString(uploadData, &bundleData); err != nil {
		return fmt.Errorf("unable to decode bundle: %v", err)
	}
	if bundleData.BundleVersion != "2.1" {
		return fmt.Errorf("bundle file is version %v, version %v expected", bundleData.BundleVersion, "2.1")
	}
	return nil
}

func CleanTags(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CleanTags")
	defer span.End()
	RenameTags(ctx)
	CountTags(ctx)
}

// sitesWithPendingUpdates returns the set of scraper IDs that have at least
// one scene flagged for re-scrape (needs_update).
func sitesWithPendingUpdates(ctx context.Context, db *gorm.DB) map[string]bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.sitesWithPendingUpdates")
	defer span.End()
	pending := map[string]bool{}
	var ids []string
	if err := db.Model(&models.Scene{}).Where("needs_update = ?", true).Pluck("DISTINCT scraper_id", &ids).Error; err != nil {
		slog.ErrorContext(ctx, "Failed to load sites", "error", err)
		return pending
	}
	for _, id := range ids {
		pending[id] = true
	}
	return pending
}

func runScrapers(ctx context.Context, knownScenes []string, toScrape string, updateSite bool, collectedScenes chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.runScrapers")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	// Always clear the running-scraper set when scraping ends, on every return
	// path (success, error or short-circuit) and across every caller, so the UI
	// never reports sites as running indefinitely.
	defer common.ClearRunningScrapers()
	defer scrape.DeleteScrapeCache(ctx)

	scrapers := models.GetScrapers(ctx)

	var sites []models.Site
	commonDb, _ := models.GetCommonDB(ctx)
	if toScrape == "_all" {
		commonDb.Find(&sites)
	} else if toScrape == "_enabled" {
		commonDb.Where(&models.Site{IsEnabled: true}).Find(&sites)
	} else {
		commonDb.Where(&models.Site{ID: toScrape}).Find(&sites)
	}

	// Scenes flagged for re-scrape (needs_update) may not appear on the first
	// page of a site's listing, so limit scraping must not apply to sites with
	// pending updates or those scenes would silently never be re-scraped.
	pendingUpdateSites := sitesWithPendingUpdates(ctx, commonDb)

	var wg models.ScrapeWG

	concurrent_scrapers := int64(common.ConcurrentScrapers)
	if concurrent_scrapers == 0 {
		concurrent_scrapers = 99999
	}
	if len(sites) > 0 {
		for _, site := range sites {
			for _, scraper := range scrapers {
				if site.ID == scraper.ID {
					limitScraping := site.LimitScraping
					if limitScraping && pendingUpdateSites[site.ID] {
						limitScraping = false
						slog.InfoContext(ctx, "Limit scraping temporarily disabled: scene(s) flagged for re-scrape", "site", site.ID)
					}
					wg.Add(1)
					go func(scraper models.Scraper, limitScraping bool) {
						ctx, span := XBVRTrace.Start(ctx, "tasks.runScraper")
						defer span.End()
						scraper.Scrape(ctx, &wg, updateSite, knownScenes, collectedScenes, singleSceneURL, singeScrapeAdditionalInfo, limitScraping)
						var site models.Site
						err := site.GetIfExist(ctx, scraper.ID)
						if err != nil {
							slog.ErrorContext(ctx, "Failed to save site", "error", err)
							return
						}
						site.Save(ctx)
					}(scraper, limitScraping)

					if wg.Count() >= concurrent_scrapers { // processing batches of 35 sites
						wg.Wait(concurrent_scrapers)
					}

				}
			}
		}
	} else {
		if singleSceneURL != "" {
			for _, scraper := range scrapers {
				if toScrape == scraper.ID {
					wg.Add(1)
					go func(scraper models.Scraper) {
						ctx, span := XBVRTrace.Start(ctx, "tasks.runScraper")
						defer span.End()
						scraper.Scrape(ctx, &wg, updateSite, knownScenes, collectedScenes, singleSceneURL, singeScrapeAdditionalInfo, false)
					}(scraper)
				}
			}
		} else {
			return errors.New("no sites enabled")
		}
	}

	wg.Wait(0)
	return nil
}

func sceneSliceAppender(ctx context.Context, collectedScenes *[]models.ScrapedScene, scenes <-chan models.ScrapedScene) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.sceneSliceAppender")
	defer span.End()
	for scene := range scenes {
		*collectedScenes = append(*collectedScenes, scene)
	}
}

func sceneDBWriter(ctx context.Context, wg *sync.WaitGroup, i *uint64, scenes <-chan models.ScrapedScene, processedScenes *[]models.ScrapedScene, lock *sync.Mutex) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.sceneDBWriter")
	defer span.End()
	defer wg.Done()

	commonDb, _ := models.GetCommonDB(ctx)
	for scene := range scenes {
		if os.Getenv("DEBUG") != "" {
			slog.InfoContext(ctx, "Saving scene", "scene_id", scene.SceneID)
		}
		if scene.OnlyUpdateScriptData {
			if config.Config.Funscripts.ScrapeFunscripts {
				models.SceneUpdateScriptData(ctx, commonDb, scene)
			}
		} else {
			if scene.MasterSiteId == "" {
				models.SceneCreateUpdateFromExternal(ctx, commonDb, scene)
			} else {
				AddAlternateSceneSource(ctx, commonDb, scene)
			}
		}
		if scene.MasterSiteId == "" {
			// Add the processed scene to the list to re/index
			lock.Lock()
			*processedScenes = append(*processedScenes, scene)
			lock.Unlock()
			atomic.AddUint64(i, 1)
		}
		if os.Getenv("DEBUG") != "" {
			slog.InfoContext(ctx, "Saved scene", "scene_id", scene.SceneID)
		}
	}
}

func ReapplyEdits(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ReapplyEdits")
	defer span.End()
	tlog := slog.With("task", "scrape")

	var actions []models.Action
	db, _ := models.GetDB(ctx)

	var count int64
	db.Model(&models.Scene{}).Where("edits_applied = ?", true).Count(&count)

	if count == 0 {
		db.Find(&actions)
	} else {
		db.Model(&actions).
			Joins("join scenes on actions.scene_id=scenes.scene_id").
			Where("scenes.edits_applied = ?", false).
			Where("scenes.deleted_at is null").
			Find(&actions)
	}

	actionCnt := 0

	for _, a := range actions {
		if actionCnt%100 == 0 {
			tlog.InfoContext(ctx, "Processing edits", "current", actionCnt+1, "total", len(actions))
		}
		actionCnt += 1

		var scene models.Scene
		err := scene.GetIfExist(ctx, a.SceneID)
		if err != nil {
			// scene has been deleted, nothing to apply
			continue
		}
		if a.ChangedColumn == "tags" || a.ChangedColumn == "cast" || a.ChangedColumn == "is_multipart" {
			if a.NewValue == "" {
				continue
			}
			prefix := string(a.NewValue[0])
			name := a.NewValue[1:]
			// Reapply Tag edits
			if a.ChangedColumn == "tags" {
				tagClean := models.ConvertTag(ctx, name)
				if tagClean != "" {
					var tag models.Tag
					tag = models.Tag{Name: tagClean}
					if got, err := gorm.G[models.Tag](db).Where("name = ?", tagClean).First(ctx); err == nil {
						tag = got
					} else if errors.Is(err, gorm.ErrRecordNotFound) {
						_ = gorm.G[models.Tag](db).Create(ctx, &tag)
					}
					if prefix == "-" {
						db.Model(&scene).Association("Tags").Delete(&tag)
					} else {
						db.Model(&scene).Association("Tags").Append(&tag)
					}
				}
			}
			// Reapply Cast edits
			if a.ChangedColumn == "cast" {
				actorName := strings.Replace(name, ".", "", -1)
				var actor models.Actor
				actor = models.Actor{Name: actorName}
				if got, err := gorm.G[models.Actor](db).Where("name = ?", actorName).First(ctx); err == nil {
					actor = got
				} else if errors.Is(err, gorm.ErrRecordNotFound) {
					_ = gorm.G[models.Actor](db).Create(ctx, &actor)
				}
				if prefix == "-" {
					db.Model(&scene).Association("Cast").Delete(&actor)
				} else {
					db.Model(&scene).Association("Cast").Append(&actor)
				}
			}
			// Reapply IsMultipart edits
			if a.ChangedColumn == "is_multipart" {
				val, _ := strconv.ParseBool(a.NewValue)
				gorm.G[models.Scene](db).Where("id = ?", scene.ID).Update(ctx, a.ChangedColumn, val)
			}
			continue
		}
		// Reapply other edits
		switch a.ChangedColumn {
		case "duration":
			i, _ := strconv.Atoi(a.NewValue)
			gorm.G[models.Scene](db).Where("id = ?", scene.ID).Update(ctx, a.ChangedColumn, i)
		case "release_date_text":
			dt, _ := time.Parse("2006-01-02", a.NewValue)
			gorm.G[models.Scene](db).Where("id = ?", scene.ID).Update(ctx, "release_date", dt)
		default:
			gorm.G[models.Scene](db).Where("id = ?", scene.ID).Update(ctx, a.ChangedColumn, a.NewValue)
		}
	}
	// Global update: mark every (non-deleted) scene's edits as applied.
	// gorm v2 rejects updates whose only WHERE is the automatic soft-delete
	// scope as global updates, so opt in explicitly (v1.9 had no such guard).
	db.Model(&models.Scene{}).Session(&gorm.Session{AllowGlobalUpdate: true}).UpdateColumn("edits_applied", true)
}

func ScrapeSingleScene(ctx context.Context, toScrape string, singleSceneURL string, singeScrapeAdditionalInfo string) models.Scene {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeSingleScene")
	defer span.End()
	var newScene models.Scene

	Scrape(ctx, toScrape, singleSceneURL, singeScrapeAdditionalInfo)
	if err := newScene.GetIfExistByURL(ctx, singleSceneURL); err == nil && newScene.ID != 0 {
		return newScene
	}
	return models.Scene{}
}
func Scrape(ctx context.Context, toScrape string, singleSceneURL string, singeScrapeAdditionalInfo string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.Scrape")
	defer span.End()
	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")
		t0 := time.Now()
		scrapeRunsCounter.Add(ctx, 1)
		tlog := slog.With("task", "scrape")
		tlog.InfoContext(ctx, "Scraping started", "started_at", t0.Format("Mon Jan _2 15:04:05 2006"))

		// Get all known scenes
		var scenes []models.Scene
		var extrefs []models.ExternalReference
		commonDb, _ := models.GetCommonDB(ctx)
		commonDb.Find(&scenes)
		commonDb.Where("external_source like 'alternate scene %'").Find(&extrefs)

		var knownScenes []string
		for i := range scenes {
			if !scenes[i].NeedsUpdate {
				knownScenes = append(knownScenes, scenes[i].SceneURL)
			}
		}
		for i := range extrefs {
			knownScenes = append(knownScenes, extrefs[i].ExternalURL)
		}

		collectedScenes := make(chan models.ScrapedScene, 250)
		var sceneCount uint64

		var processedScenes []models.ScrapedScene
		var processedScenesLock sync.Mutex

		var wg sync.WaitGroup
		wg.Add(1)
		go sceneDBWriter(ctx, &wg, &sceneCount, collectedScenes, &processedScenes, &processedScenesLock)

		// Start scraping
		if e := runScrapers(ctx, knownScenes, toScrape, true, collectedScenes, singleSceneURL, singeScrapeAdditionalInfo); e != nil {
			tlog.ErrorContext(ctx, "Scraping failed", "error", e)
			common.RecordScrapeMessage("Scraping failed")
		} else {
			// Notify DB Writer threads that there are no more scenes
			close(collectedScenes)

			// Wait for DB Writer threads to complete
			wg.Wait()

			// Send a signal to clean up the progress bars just in case
			slog.InfoContext(ctx, "DONE", "task", "scraperProgress")
			common.RecordScrapeMessage("Scrape complete")

			var dummyAka models.Aka
			dummyAka.UpdateAkaSceneCastRecords(ctx)

			var dummyTagGroup models.TagGroup
			dummyTagGroup.UpdateSceneTagRecords(ctx)

			if config.Config.Advanced.ScrapeActorAfterScene {
				go ScrapeActors(ctx)
			}

			tlog.InfoContext(ctx, "Updating tag counts")
			CountTags(ctx)
			dummyAka.RefreshAkaActorNames(ctx)

			tlog.InfoContext(ctx, "Reapplying edits")
			ReapplyEdits(ctx)

			IndexScrapedScenes(ctx, &processedScenes)
			if config.Config.Advanced.LinkScenesAfterSceneScraping {
				MatchAlternateSources(ctx)
			}

			tlog.InfoContext(ctx, "Scraped new scenes",
				"count", sceneCount,
				"duration", time.Since(t0).Round(time.Second))
			scrapedScenesCounter.Add(ctx, int64(sceneCount))
			scrapeDuration.Record(ctx, time.Since(t0).Seconds())

		}
	}
}

func ScrapeJAVR(ctx context.Context, queryString string, scraper string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeJAVR")
	defer span.End()
	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")
		t0 := time.Now()
		scrapeRunsCounter.Add(ctx, 1)
		tlog := slog.With("task", "scrape")
		tlog.InfoContext(ctx, "Scraping started", "started_at", t0.Format("Mon Jan _2 15:04:05 2006"))

		config.Config.ScraperSettings.Javr.JavrScraper = scraper
		config.SaveConfig(ctx)

		// Start scraping
		var collectedScenes []models.ScrapedScene

		if scraper == "javlibrary" {
			tlog.InfoContext(ctx, "Scraping JavLibrary")
			scrape.ScrapeJavLibrary(ctx, &collectedScenes, queryString)
		} else if scraper == "r18d" {
			tlog.InfoContext(ctx, "Scraping R18.dev")
			scrape.ScrapeR18D(ctx, &collectedScenes, queryString)
		} else if scraper == "javland" {
			tlog.InfoContext(ctx, "Scraping JavLand")
			scrape.ScrapeJavLand(ctx, &collectedScenes, queryString)
		} else {
			tlog.InfoContext(ctx, "Scraping JavDB")
			scrape.ScrapeJavDB(ctx, &collectedScenes, queryString)
		}

		if len(collectedScenes) > 0 {
			db, _ := models.GetDB(ctx)
			for i := range collectedScenes {
				models.SceneCreateUpdateFromExternal(ctx, db, collectedScenes[i])
			}

			tlog.InfoContext(ctx, "Updating tag counts")
			CountTags(ctx)
			IndexScrapedScenes(ctx, &collectedScenes)

			tlog.InfoContext(ctx, "Scraped new scenes",
				"count", len(collectedScenes),
				"duration", time.Since(t0).Round(time.Second))
			scrapedScenesCounter.Add(ctx, int64(len(collectedScenes)))
			scrapeDuration.Record(ctx, time.Since(t0).Seconds())
		} else {
			tlog.InfoContext(ctx, "No new scenes scraped")
		}

	}
}

func ScrapeTPDB(ctx context.Context, apiToken string, sceneUrl string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScrapeTPDB")
	defer span.End()
	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")
		t0 := time.Now()
		scrapeRunsCounter.Add(ctx, 1)
		tlog := slog.With("task", "scrape")
		tlog.InfoContext(ctx, "Scraping started", "started_at", t0.Format("Mon Jan _2 15:04:05 2006"))

		// Get all known scenes
		var scenes []models.Scene
		db, _ := models.GetDB(ctx)
		db.Find(&scenes)

		var knownScenes []string
		for i := range scenes {
			knownScenes = append(knownScenes, scenes[i].SceneURL)
		}

		// Start scraping
		var collectedScenes []models.ScrapedScene

		// when the UI passes back the redacted placeholder (or nothing), fall back
		// to the stored token instead of sending "***" to the TPDB API
		if apiToken == "" || apiToken == config.RedactedSecret {
			apiToken = config.Config.Vendor.TPDB.ApiToken
		}

		tlog.InfoContext(ctx, "Scraping TPDB")
		err := scrape.ScrapeTPDB(ctx, knownScenes, &collectedScenes, apiToken, sceneUrl)

		if err != nil {
			tlog.ErrorContext(ctx, "Scraping TPDB failed", "error", err)
		} else if len(collectedScenes) > 0 {
			// At this point we know the API Token is correct, so we will save
			// it to the config store (unless the redacted placeholder from the
			// state endpoint was passed back)
			if config.Config.Vendor.TPDB.ApiToken != apiToken && apiToken != config.RedactedSecret {
				config.Config.Vendor.TPDB.ApiToken = apiToken
				config.SaveConfig(ctx)
			}

			db, _ := models.GetDB(ctx)
			for i := range collectedScenes {
				models.SceneCreateUpdateFromExternal(ctx, db, collectedScenes[i])
			}

			tlog.InfoContext(ctx, "Updating tag counts")
			CountTags(ctx)
			SearchIndex(ctx)

			tlog.InfoContext(ctx, "Scraped new scenes",
				"count", len(collectedScenes),
				"duration", time.Since(t0).Round(time.Second))
			scrapedScenesCounter.Add(ctx, int64(len(collectedScenes)))
			scrapeDuration.Record(ctx, time.Since(t0).Seconds())
		} else {
			tlog.InfoContext(ctx, "No new scenes scraped")
		}

	}
}

func ExportBundle(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ExportBundle")
	defer span.End()
	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")
		t0 := time.Now()

		tlog := slog.With("task", "scrape")
		tlog.InfoContext(ctx, "Exporting content bundle...")

		var knownScenes []string
		collectedScenes := make(chan models.ScrapedScene, 100)

		var scrapedScenes []models.ScrapedScene
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			ctx, span := XBVRTrace.Start(ctx, "tasks.ExportBundle.appender")
			defer span.End()
			defer wg.Done()
			sceneSliceAppender(ctx, &scrapedScenes, collectedScenes)
		}()

		runScrapers(ctx, knownScenes, "_enabled", false, collectedScenes, "", "")

		// Notify the appender that there are no more scenes, and wait for it
		// to finish before reading scrapedScenes (previously the channel was
		// never closed — leaking the goroutine — and scrapedScenes was read
		// while the appender could still be writing to it)
		close(collectedScenes)
		wg.Wait()

		out := ContentBundle{
			Timestamp:     time.Now().UTC(),
			BundleVersion: "1",
			Scenes:        scrapedScenes,
		}

		content, err := json.MarshalIndent(out, "", " ")
		if err == nil {
			fName := filepath.Join(common.DownloadDir, fmt.Sprintf("content-bundle-v1-%v.json", time.Now().Unix()))
			err = os.WriteFile(fName, content, 0644)
			if err == nil {
				tlog.InfoContext(ctx, "Export completed", "duration", time.Since(t0), "file", fName)
			}
		}
	}
}

func ImportBundle(ctx context.Context, uploadData string) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ImportBundle")
	defer span.End()

	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")

		tlog := slog.With("task", "scrape")

		var bundleData ContentBundle
		tlog.InfoContext(ctx, "Restoring bundle ...")

		err := json.Unmarshal([]byte(uploadData), &bundleData)

		if err == nil {
			if bundleData.BundleVersion != "1" {
				tlog.InfoContext(ctx, "Restore Failed! Bundle file is version", "bundle_version", bundleData.BundleVersion, "expected_version", "1")
				return
			}

			ImportBundleV1(ctx, bundleData)
			tlog.InfoContext(ctx, "Import complete")
		} else {
			tlog.ErrorContext(ctx, "Import failed: unable to decode bundle", "error", err)
		}
	}
}

func ImportBundleV1(ctx context.Context, bundleData ContentBundle) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ImportBundleV1")
	defer span.End()
	tlog := slog.With("task", "scrape")
	db, _ := models.GetDB(ctx)

	for i := range bundleData.Scenes {
		tlog.InfoContext(ctx, "Importing scenes", "current", i+1, "total", len(bundleData.Scenes))
		models.SceneCreateUpdateFromExternal(ctx, db, bundleData.Scenes[i])
	}

}

func BackupBundle(ctx context.Context, inclAllSites bool, onlyIncludeOfficalSites bool, inclScenes bool, inclFileLinks bool, inclCuepoints bool, inclHistory bool, inclPlaylists bool, InclActorAkas bool, inclTagGroups bool, inclVolumes bool, inclSites bool, inclActions bool, inclExtRefs bool, inclActors bool, inclActorActions bool, inclConfig bool, extRefSubset string, playlistId string, outputBundleFilename string, version string, bundlePassword string) string {
	ctx, span := XBVRTrace.Start(ctx, "tasks.BackupBundle")
	defer span.End()
	var out BackupContentBundle
	var content []byte
	exportCnt := 0

	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")
		t0 := time.Now()

		tlog := slog.With("task", "scrape")
		tlog.InfoContext(ctx, "Backing up content bundle...")

		if outputBundleFilename == "" {
			outputBundleFilename = "xbvr-content-bundle.json"
		}
		if version == "" {
			version = "2.1"
		}

		db, _ := models.GetDB(ctx)

		var scenes []models.Scene
		backupSceneList := []models.Scene{}
		backupCupointList := []BackupSceneCuepoint{}
		backupFileLinkList := []BackupFileLink{}
		backupHistoryList := []BackupSceneHistory{}
		backupActionList := []BackupSceneAction{}
		backupActionActorList := []BackupActionActor{}

		if inclScenes || inclFileLinks || inclCuepoints || inclHistory || inclActions {
			var selectedSites []models.Site
			if !inclAllSites || onlyIncludeOfficalSites {
				tx := db.Model(&selectedSites)
				if !inclAllSites {
					tx = tx.Where(&models.Site{IsEnabled: true})
				}
				if onlyIncludeOfficalSites {
					tx = tx.Where("name not like ?", "%(Custom %)")
				}
				tx.Find(&selectedSites)
			}

			if playlistId != "0" {
				// the user selected a Saved Search, filter scenes on that
				playlist := models.Playlist{}
				playlist, _ = gorm.G[models.Playlist](db).Where("id = ?", playlistId).First(ctx)
				var r models.RequestSceneList
				json.Unmarshal([]byte(playlist.SearchParams), &r)
				r.Limit = optional.NewInt(100000)

				q := models.QueryScenes(ctx, r, false)
				scenes = q.Scenes
			} else {
				// no saved search, so get all scenes
				db.Select("id, scene_id").Find(&scenes)
			}

			var err error
			for cnt, scene := range scenes {
				if cnt%500 == 0 {
					tlog.InfoContext(ctx, "Reading scenes", "current", cnt+1, "total", len(scenes), "selected", exportCnt)
				}

				// check if the scene is for a site we want
				if !inclAllSites || onlyIncludeOfficalSites {
					idx := FindSite(ctx, selectedSites, GetScraperId(ctx, scene.SceneID, db))
					if idx < 0 {
						continue
					}
				}

				err = db.Preload("Files").
					Preload("Cuepoints").
					Preload("History").
					// do not export tag groups  or they will load back as real tags not tag groups
					Preload("Tags", "substr(name, 1, 10)<>'tag group:'").
					// do not export aka actors or they will load back as real actors not aka groups
					Preload("Cast", "substr(name, 1, 4)<>'aka:'").
					Where(&models.Scene{ID: scene.ID}).First(&scene).Error

				if err != nil {
					tlog.ErrorContext(ctx, "Error reading scene", "scene_id", scene.SceneID)
				}

				if len(scene.History) > 0 && inclHistory {
					backupHistoryList = append(backupHistoryList, BackupSceneHistory{SceneID: scene.SceneID, History: scene.History})
				}

				sceneAction := []models.Action{}
				if inclActions {
					db.Where(&models.Action{SceneID: scene.SceneID}).Find(&sceneAction)
					if len(sceneAction) > 0 {
						backupActionList = append(backupActionList, BackupSceneAction{SceneID: scene.SceneID, Actions: sceneAction})
					}
				}

				if inclCuepoints && len(scene.Cuepoints) > 0 {
					backupCupointList = append(backupCupointList, BackupSceneCuepoint{SceneID: scene.SceneID, Cuepoints: scene.Cuepoints})
				}
				if inclFileLinks && len(scene.Files) > 0 {
					backupFileLinkList = append(backupFileLinkList, BackupFileLink{SceneID: scene.SceneID, Files: scene.Files})
				}
				if inclScenes {
					scene.Files = []models.File{}
					scene.Cuepoints = []models.SceneCuepoint{}
					scene.History = []models.History{}
					backupSceneList = append(backupSceneList, scene)
				}
				if err != nil {
					tlog.ErrorContext(ctx, "Error reading scene", "scene_id", scene.ID, "error", err)
				}
				exportCnt += 1
			}
		}

		var volumes []models.Volume
		if inclVolumes {
			volumes, _ = gorm.G[models.Volume](db).Find(ctx)
		}
		var playlists []models.Playlist
		if inclPlaylists {
			playlists, _ = gorm.G[models.Playlist](db).Find(ctx)
		}

		var sites []models.Site
		if inclSites {
			sites, _ = gorm.G[models.Site](db).Find(ctx)
		}

		var akas []models.Aka
		if InclActorAkas {
			db.Preload("AkaActor").Preload("Akas").Find(&akas)
		}

		var tagGroups []models.TagGroup
		if inclTagGroups {
			db.Preload("TagGroupTag").Preload("Tags").Find(&tagGroups)
		}

		var externalReferences []models.ExternalReference
		var filteredxternalReferences []models.ExternalReference
		if inclExtRefs {
			lastMessage := time.Now()
			switch extRefSubset {
			case "":
				db.Order("external_source").Order("external_source").Order("external_id").Find(&externalReferences)
			case "manual_matched", "deleted_match":
				db.Where("external_source like 'alternate scene %'").Order("external_source").Order("external_id").Find(&externalReferences)
			}
			recCnt := 0
			for idx, ref := range externalReferences {
				if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
					tlog.InfoContext(ctx, "Reading external references", "current", recCnt, "total", len(externalReferences))
					lastMessage = time.Now()
				}
				var links []models.ExternalReferenceLink
				switch extRefSubset {
				case "", "all":
					db.Where("external_reference_id = ?", ref.ID).Order("external_source").Order("external_id").Find(&links)
					externalReferences[idx].XbvrLinks = links
				case "manual_matched":
					db.Where("external_reference_id = ? and match_type=99999", ref.ID).Order("external_source").Order("external_id").Find(&links)
					if len(links) > 0 {
						externalReferences[idx].XbvrLinks = links
						filteredxternalReferences = append(filteredxternalReferences, externalReferences[idx])
					}
				case "deleted_match":
					db.Where("external_reference_id = ? and match_type=-1 and internal_name_id='deleted'", ref.ID).Order("external_source").Order("external_id").Find(&links)
					if len(links) > 0 {
						externalReferences[idx].XbvrLinks = links
						filteredxternalReferences = append(filteredxternalReferences, externalReferences[idx])
					}
				}
				recCnt += 1
			}
			if extRefSubset != "" {
				externalReferences = filteredxternalReferences
			}
			tlog.InfoContext(ctx, "Reading external references", "current", recCnt, "total", len(externalReferences))
		}

		var actors []models.Actor
		if inclActors {
			actors, _ = gorm.G[models.Actor](db).Find(ctx)
		}

		var actionActors []models.ActionActor
		if inclActorActions {
			db.Order("actor_id, created_at").Find(&actionActors)
			if len(actionActors) > 1 {
				var actorsActions BackupActionActor
				lastActorId := uint(0)
				for _, action := range actionActors {
					if action.ActorID != lastActorId && lastActorId != 0 {
						var actor models.Actor
						actor.GetIfExistByPK(ctx, lastActorId)
						actorsActions.ActorName = actor.Name
						backupActionActorList = append(backupActionActorList, actorsActions)
						actorsActions = BackupActionActor{}
					}
					actorsActions.ActionActors = append(actorsActions.ActionActors, action)
					lastActorId = action.ActorID
				}
				var actor models.Actor
				actor.GetIfExistByPK(ctx, lastActorId)
				actorsActions.ActorName = actor.Name
				backupActionActorList = append(backupActionActorList, actorsActions)
			}
		}
		var kvs []models.KV
		if inclConfig {
			db.Where("`key` not like 'lock%'").Find(&kvs)
			protected, err := protectCredentialKVs(ctx, kvs, bundlePassword)
			if err != nil {
				tlog.ErrorContext(ctx, "Backup aborted", "error", err)
				return ""
			}
			kvs = protected
		}

		var err error
		out = BackupContentBundle{
			Timestamp:     time.Now().UTC(),
			BundleVersion: version,
			Volumne:       volumes,
			Playlists:     playlists,
			Sites:         sites,
			Scenes:        backupSceneList,
			FilesLinks:    backupFileLinkList,
			Cuepoints:     backupCupointList,
			History:       backupHistoryList,
			Actions:       backupActionList,
			Akas:          akas,
			TagGroups:     tagGroups,
			ExternalRefs:  externalReferences,
			Actors:        actors,
			ActionActors:  backupActionActorList,
			Kvs:           kvs,
		}

		content, err = bundleJSON.MarshalIndent(out, "", " ")

		if err == nil {
			fName := filepath.Join(common.DownloadDir, outputBundleFilename)
			err = os.WriteFile(fName, content, 0644)
			if err == nil {
				tlog.InfoContext(ctx, "Backup file generated, ready to download", "duration", time.Since(t0), "selected", exportCnt)
			} else {
				tlog.InfoContext(ctx, "Error in Backup file generation, ready to download", "duration", time.Since(t0), "selected", exportCnt)
			}
		}
	}
	return string(content)
}

func RestoreBundle(ctx context.Context, request RequestRestore) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreBundle")
	defer span.End()
	tlog := slog.With("task", "scrape")
	if request.BundleUrl != "" {
		if err := common.ValidateOutboundURL(ctx, request.BundleUrl); err != nil {
			tlog.WarnContext(ctx, "Rejected bundle URL", "url", request.BundleUrl, "error", err)
			return
		}
		tlog.InfoContext(ctx, "Downloading data", "url", request.BundleUrl)
		data, err := downloadBundle(ctx, request.BundleUrl)
		if err != nil {
			tlog.ErrorContext(ctx, "Failed to download bundle", "error", err)
			return
		}
		request.UploadData = data
	}

	if strings.Contains(request.UploadData, "\"bundleVersion\":\"1\"") {
		ImportBundle(ctx, request.UploadData)
		return
	}
	if !models.CheckLock(ctx, "scrape") {
		models.CreateLock(ctx, "scrape")
		defer models.RemoveLock(ctx, "scrape")

		var bundleData BackupContentBundle
		tlog.InfoContext(ctx, "Restoring data ...")

		err := bundleJSON.UnmarshalFromString(request.UploadData, &bundleData)

		if err == nil {
			if bundleData.BundleVersion != "2.1" {
				tlog.InfoContext(ctx, "Restore Failed! Bundle file has unexpected version", "bundle_version", bundleData.BundleVersion, "expected_version", "2.1")
				return
			}
			// Pre-flight: verify the bundle password against every encrypted
			// credential value before restoring anything — a missing or wrong
			// password aborts the whole restore instead of silently skipping
			// fields. Unencrypted bundles pass through.
			if request.InclConfig {
				if err := VerifyBundlePassword(ctx, bundleData.Kvs, request.BundlePassword); err != nil {
					tlog.ErrorContext(ctx, "Restore aborted", "error", err)
					return
				}
			}
			db, _ := models.GetDB(ctx)

			var selectedSites []models.Site
			if !request.InclAllSites || request.OfficalSitesOnly {
				tx := db.Model(&selectedSites)
				if !request.InclAllSites {
					tx = tx.Where(&models.Site{IsEnabled: true})
				}
				if request.OfficalSitesOnly {
					tx = tx.Where("name not like ?", "%(Custom %)")
				}
				tx.Find(&selectedSites)
			}

			if request.InclVolumes {
				RestoreMediaPaths(ctx, bundleData.Volumne, request.Overwrite, db)
			}
			if request.InclPlaylists {
				RestorePlaylist(ctx, bundleData.Playlists, request.Overwrite, db)
			}
			if request.InclSites {
				RestoreSites(ctx, bundleData.Sites, request.Overwrite, db)
			}
			if request.InclScenes {
				RestoreScenes(ctx, bundleData.Scenes, request.InclAllSites, selectedSites, request.Overwrite, request.InclCuepoints, request.InclFileLinks, request.InclHistory, db)
			}
			if request.InclCuepoints {
				RestoreCuepoints(ctx, bundleData.Cuepoints, request.InclAllSites, selectedSites, request.Overwrite, db)
			}
			if request.InclFileLinks {
				RestoreSceneFileLinks(ctx, bundleData.FilesLinks, request.InclAllSites, selectedSites, request.Overwrite, db)
			}
			if request.InclHistory {
				RestoreHistory(ctx, bundleData.History, request.InclAllSites, selectedSites, request.Overwrite, db)
			}
			if request.InclActions {
				RestoreActions(ctx, bundleData.Actions, request.InclAllSites, selectedSites, request.Overwrite, db)
			}
			if request.InclActorAkas {
				RestoreAkas(ctx, bundleData.Akas, request.Overwrite, db)
			}
			if request.InclTagGroups {
				RestoreTagGroups(ctx, bundleData.TagGroups, request.Overwrite, db)
			}

			if request.InclScenes || request.InclFileLinks {
				UpdateSceneStatus(ctx, db)
			}

			if request.InclScenes || request.InclActorAkas {
				var aka models.Aka
				aka.UpdateAkaSceneCastRecords(ctx)
			}
			if request.InclScenes || request.InclTagGroups {
				var tagGroup models.TagGroup
				tagGroup.UpdateSceneTagRecords(ctx)
			}
			if request.InclExternalRefs {
				RestoreExternalRefs(ctx, bundleData.ExternalRefs, request.Overwrite, request.ExtRefSubset, db)
			}
			if request.InclActors {
				RestoreActors(ctx, bundleData.Actors, request.Overwrite, db)
			}
			if request.InclActorActions {
				RestoreActionActors(ctx, bundleData.ActionActors, request.Overwrite, db)
			}
			if request.InclConfig {
				RestoreKvs(ctx, bundleData.Kvs, request.BundlePassword, db)
			}

			if request.InclScenes {
				CountTags(ctx)
				IndexScenes(ctx, &(bundleData.Scenes))
			}

			tlog.InfoContext(ctx, "Restore complete")
		} else {
			tlog.ErrorContext(ctx, "Restore failed: unable to decode bundle", "error", err)
		}
	}
}

func RestoreScenes(ctx context.Context, scenes []models.Scene, inclAllSites bool, selectedSites []models.Site, overwrite bool, inclCuepoints bool, inclFileLinks bool, inclHistory bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreScenes")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring scenes")

	addedCnt := 0
	for sceneCnt, scene := range scenes {
		if sceneCnt%250 == 0 {
			tlog.InfoContext(ctx, "Processing scenes", "current", sceneCnt+1, "total", len(scenes))
		}
		// check if the scene is for a site we want
		if !inclAllSites {
			idx := FindSite(ctx, selectedSites, scene.ScraperId)
			if idx < 0 {
				continue
			}
		}
		var found models.Scene
		found, _ = gorm.G[models.Scene](db).Where("scene_id = ?", scene.SceneID).First(ctx)

		for i := 0; i <= len(scene.Cast)-1; i++ {
			var tmpActor models.Actor
			tmpActor = models.Actor{Name: scene.Cast[i].Name}
			if got, err := gorm.G[models.Actor](db).Where("name = ?", scene.Cast[i].Name).First(ctx); err == nil {
				tmpActor = got
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				_ = gorm.G[models.Actor](db).Create(ctx, &tmpActor)
			}
			scene.Cast[i] = tmpActor
		}
		for i := 0; i <= len(scene.Tags)-1; i++ {
			var tmpTag models.Tag
			tmpTag = models.Tag{Name: scene.Tags[i].Name}
			if got, err := gorm.G[models.Tag](db).Where("name = ?", scene.Tags[i].Name).First(ctx); err == nil {
				tmpTag = got
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				_ = gorm.G[models.Tag](db).Create(ctx, &tmpTag)
			}
			scene.Tags[i] = tmpTag
		}
		var site models.Site
		siteErr := site.GetIfExist(ctx, scene.ScraperId)
		if siteErr != nil {
			scene.IsSubscribed = site.Subscribed
		}

		if found.ID == 0 { // id = 0 is a new record
			scene.ID = 0 // dont use the id from json
			models.SaveWithRetry(ctx, db, &scene)
			addedCnt++
		} else {
			if overwrite {
				scene.ID = found.ID // use the Id from the existing db record
				models.SaveWithRetry(ctx, db, &scene)
				addedCnt++
			}
		}
	}
	tlog.InfoContext(ctx, "Scenes restored", "count", addedCnt)
}

func RestoreCuepoints(ctx context.Context, sceneCuepointList []BackupSceneCuepoint, inclAllSites bool, selectedSites []models.Site, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreCuepoints")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring scene cuepoints")

	addedCnt := 0
	for cnt, cuepoints := range sceneCuepointList {
		if cnt%500 == 0 {
			tlog.InfoContext(ctx, "Processing cuepoints", "current", cnt+1, "total", len(sceneCuepointList))
		}
		// check if the scene is for a site we want
		if !inclAllSites {
			idx := FindSite(ctx, selectedSites, GetScraperId(ctx, cuepoints.SceneID, db))
			if idx < 0 {
				continue
			}
		}
		var found models.Scene
		found, _ = gorm.G[models.Scene](db).Preload("Cuepoints", nil).Where("scene_id = ?", cuepoints.SceneID).First(ctx)
		if found.ID == 0 || len(cuepoints.Cuepoints)+len(found.Cuepoints) == 0 {
			continue
		} else {
			for i, cp := range cuepoints.Cuepoints {
				cp.SceneID = found.ID
				cp.ID = 0
				cuepoints.Cuepoints[i] = cp
			}
			if overwrite || len(found.Cuepoints) == 0 {
				if len(cuepoints.Cuepoints)+len(found.Cuepoints) > 0 {
					if len(found.Cuepoints) > 0 {
						_, err := gorm.G[models.SceneCuepoint](db).Where("scene_id = ?", found.ID).Delete(ctx)
						//models.SaveWithRetry(ctx, db, &del)
						if err != nil {
							tlog.InfoContext(ctx, "Eror deleteing cuepoints")
						}
					}
					found.Cuepoints = cuepoints.Cuepoints
					models.SaveWithRetry(ctx, db, &found)
					addedCnt++
				}
			}
		}
	}
	tlog.InfoContext(ctx, "Scenes with cuepoints restored", "count", addedCnt)
}

func RestoreSceneFileLinks(ctx context.Context, backupFileList []BackupFileLink, inclAllSites bool, selectedSites []models.Site, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreSceneFileLinks")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring scene matched files")

	var volumes []models.Volume
	db.Find(&volumes)

	addedCnt := 0
	for cnt, backupSceneFiles := range backupFileList {
		if cnt%500 == 0 {
			tlog.InfoContext(ctx, "Processing files", "current", cnt+1, "total", len(backupFileList))
		}

		// check if the scene is for a site we want
		if !inclAllSites {
			idx := FindSite(ctx, selectedSites, GetScraperId(ctx, backupSceneFiles.SceneID, db))
			if idx < 0 {
				continue
			}
		}
		addedCnt++
		if overwrite {
			gorm.G[models.File](db).Where("scene_id = ?", backupSceneFiles.SceneID).Delete(ctx)
		}

		for _, scenefile := range backupSceneFiles.Files {
			var found models.File
			db.Where(&models.File{Filename: scenefile.Filename, Path: scenefile.Path}).Find(&found)

			if found.ID == 0 {
				scenefile.ID = 0
				voldId := FindNewVolumeId(ctx, volumes, scenefile.Path)
				if voldId == -1 {
					tlog.InfoContext(ctx, "No volume for path, skipping", "path", scenefile.Path)
					continue // no volume, can't add
				}
				s := models.Scene{}
				db.Where(&models.Scene{SceneID: backupSceneFiles.SceneID}).Find(&s)
				scenefile.SceneID = s.ID
				scenefile.VolumeID = uint(voldId)
				models.SaveWithRetry(ctx, db, &scenefile)
			} else {
				if found.SceneID == 0 {
					s := models.Scene{}
					db.Where(&models.Scene{SceneID: backupSceneFiles.SceneID}).Find(&s)
					found.SceneID = s.ID
					models.SaveWithRetry(ctx, db, &found)
				}
			}
		}
	}
	tlog.InfoContext(ctx, "Scenes with file links restored", "count", addedCnt)
}

func RestoreHistory(ctx context.Context, sceneHistoryList []BackupSceneHistory, inclAllSites bool, selectedSites []models.Site, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreHistory")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring scene watch history")

	addedCnt := 0
	for cnt, histories := range sceneHistoryList {
		if cnt%500 == 0 {
			tlog.InfoContext(ctx, "Processing history", "current", cnt+1, "total", len(sceneHistoryList))
		}
		// check if the scene is for a site we want
		if !inclAllSites {
			idx := FindSite(ctx, selectedSites, GetScraperId(ctx, histories.SceneID, db))
			if idx < 0 {
				continue
			}
		}
		var found models.Scene
		found, _ = gorm.G[models.Scene](db).Preload("History", nil).Where("scene_id = ?", histories.SceneID).First(ctx)
		if found.ID == 0 || len(histories.History)+len(found.History) == 0 {
			continue
		} else {
			changed := false
			for i, cp := range histories.History {
				cp.SceneID = found.ID
				cp.ID = 0
				histories.History[i] = cp
			}
			if overwrite || len(found.History) == 0 {
				if len(histories.History)+len(found.History) > 0 {
					if len(found.History) > 0 {
						_, err := gorm.G[models.History](db).Where("scene_id = ?", found.ID).Delete(ctx)
						//models.SaveWithRetry(ctx, db, &del)
						if err != nil {
							tlog.InfoContext(ctx, "Eror deleteing history")
						}
					}
					found.History = histories.History
					models.SaveWithRetry(ctx, db, &found)
					addedCnt++
				}
			} else {
				for _, historyEntry := range histories.History {
					cpIdx, _ := CheckHistory(ctx, found.History, historyEntry)
					if cpIdx < 0 {
						found.History = append(found.History, historyEntry)
						changed = true
					}
				}
				if changed {
					models.SaveWithRetry(ctx, db, &found)
					addedCnt++
				}
			}
		}
	}
	tlog.InfoContext(ctx, "Scenes with history restored", "count", addedCnt)
}
func RestoreActions(ctx context.Context, sceneActionList []BackupSceneAction, inclAllSites bool, selectedSites []models.Site, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreActions")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring scene edits")

	addedCnt := 0
	for cnt, actions := range sceneActionList {
		if cnt%500 == 0 {
			tlog.InfoContext(ctx, "Processing actions", "current", cnt+1, "total", len(sceneActionList))
		}
		// check if the scene is for a site we want
		if !inclAllSites {
			idx := FindSite(ctx, selectedSites, GetScraperId(ctx, actions.SceneID, db))
			if idx < 0 {
				continue
			}
		}

		if overwrite {
			if len(actions.Actions) > 0 {
				_, err := gorm.G[models.Action](db).Where("scene_id = ?", actions.SceneID).Delete(ctx)
				if err != nil {
					tlog.InfoContext(ctx, "Error deleting old actions", "error", err)
				}
			}
		} else {
			var existingAction models.Action
			existingAction, _ = gorm.G[models.Action](db).Where("scene_id = ?", actions.SceneID).First(ctx)
			if existingAction.ID > 0 {
				tlog.InfoContext(ctx, "Actions already exist for scene, cannot add new actions, use Overwrite+New", "scene_id", actions.SceneID)
				continue
			}

		}
		for _, action := range actions.Actions {
			action.ID = 0
			models.SaveWithRetry(ctx, db, &action)
		}
		addedCnt++
	}
	tlog.InfoContext(ctx, "Scenes with actions restored", "count", addedCnt)
}

func RestoreMediaPaths(ctx context.Context, mediaPaths []models.Volume, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreMediaPaths")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring media paths")

	addedCnt := 0
	for _, mediaPath := range mediaPaths {
		var found models.Volume
		found, _ = gorm.G[models.Volume](db).Where("path = ?", mediaPath.Path).First(ctx)

		if found.ID == 0 { // id = 0 is a new record
			mediaPath.ID = 0 // dont use the id from json
			models.SaveWithRetry(ctx, db, &mediaPath)
			addedCnt++
		} else {
			if overwrite {
				mediaPath.ID = found.ID // use the Id from the existing db record
				models.SaveWithRetry(ctx, db, &mediaPath)
				addedCnt++
			}
		}
	}
	tlog.InfoContext(ctx, "Media paths restored", "count", addedCnt)
}

func RestorePlaylist(ctx context.Context, playlists []models.Playlist, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestorePlaylist")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring playlists")

	addedCnt := 0
	for _, playlist := range playlists {
		var found models.Playlist
		found, _ = gorm.G[models.Playlist](db).Where("name = ? AND playlist_type = ?", playlist.Name, playlist.PlaylistType).First(ctx)

		if found.ID == 0 { // id = 0 is a new record
			playlist.ID = 0 // dont use the id from json
			models.SaveWithRetry(ctx, db, &playlist)
			addedCnt++
		} else {
			if overwrite {
				playlist.ID = found.ID // use the Id from the existing db record
				models.SaveWithRetry(ctx, db, &playlist)
				addedCnt++
			}
		}
	}
	tlog.InfoContext(ctx, "Saved Searches restored", "count", addedCnt)
}

func RestoreSites(ctx context.Context, sites []models.Site, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreSites")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring sites")

	addedCnt := 0
	for _, site := range sites {
		var found models.Site
		found, _ = gorm.G[models.Site](db).Where("name = ?", site.Name).First(ctx)

		if found.ID != "" { // id = "" is a new record
			// restore fields that should not be overwritten from the eisting record
			site.ID = found.ID
			site.AvatarURL = found.AvatarURL
			site.IsBuiltin = found.IsBuiltin
			site.LastUpdate = found.LastUpdate
			models.SaveWithRetry(ctx, db, &site)
			addedCnt++
		}
		db.Model(&models.Scene{}).Where("scraper_id = ?", site.ID).Update("is_subscribed", site.Subscribed)
	}
	tlog.InfoContext(ctx, "Sites restored", "count", addedCnt)
}

func RestoreAkas(ctx context.Context, akas []models.Aka, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreAkas")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring Actor Akas")

	addedCnt := 0
	for _, aka := range akas {
		var found models.Aka
		name := aka.AkaNameSortedAlphabetcally(ctx)
		found, _ = gorm.G[models.Aka](db).Preload("AkaActor", nil).Where("name = ?", name).First(ctx)

		if found.ID == 0 { // id = 0 is a new record
			CheckActors(ctx, &aka, 0, db)
			aka.ID = 0 // dont use the id from json
			aka.Name = name
			models.SaveWithRetry(ctx, db, &aka)
			addedCnt++
		} else {
			if overwrite {
				CheckActors(ctx, &aka, found.AkaActorId, db)
				aka.ID = found.ID // use the Id from the existing db record
				models.SaveWithRetry(ctx, db, &aka)
				addedCnt++
			}
		}
	}
	tlog.InfoContext(ctx, "Actor Akas restored", "count", addedCnt)
}

func CheckActors(ctx context.Context, aka *models.Aka, aka_actor_id uint, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CheckActors")
	defer span.End()
	// check an aka actor exists
	if aka_actor_id == 0 {
		models.SaveWithRetry(ctx, db, &aka.AkaActor)
		aka.AkaActorId = aka.AkaActor.ID
	} else {
		aka.AkaActorId = aka_actor_id
		aka.AkaActor.ID = aka_actor_id
	}
	for idx, actor := range aka.Akas {
		var found models.Actor

		found, _ = gorm.G[models.Actor](db).Where("name = ?", actor.Name).First(ctx)
		if found.ID != 0 {
			//models.SaveWithRetry(ctx, db, &found)
			aka.Akas[idx].ID = found.ID
		}
	}

}

func RestoreTagGroups(ctx context.Context, tagGroups []models.TagGroup, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreTagGroups")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring Tag Groups")

	addedCnt := 0
	for _, tagGroup := range tagGroups {
		var found models.TagGroup
		found, _ = gorm.G[models.TagGroup](db).Preload("TagGrou", nil).Where("name = ?", tagGroup.Name).First(ctx)

		if found.ID == 0 { // id = 0 is a new record
			CheckTagGroup(ctx, &tagGroup, 0, db)
			tagGroup.ID = 0 // dont use the id from json
			models.SaveWithRetry(ctx, db, &tagGroup)
			addedCnt++
		} else {
			if overwrite {
				CheckTagGroup(ctx, &tagGroup, found.TagGroupTagId, db)
				tagGroup.ID = found.ID // use the Id from the existing db record
				models.SaveWithRetry(ctx, db, &tagGroup)
				addedCnt++
			}
		}
	}
	tlog.InfoContext(ctx, "Tag Groups restored", "count", addedCnt)
}

func CheckTagGroup(ctx context.Context, tagGroup *models.TagGroup, tag_group_tag_id uint, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CheckTagGroup")
	defer span.End()
	// check an tag grouup exists
	if tag_group_tag_id == 0 {
		models.SaveWithRetry(ctx, db, &tagGroup.TagGroupTag)
		tagGroup.TagGroupTagId = tagGroup.TagGroupTag.ID
	} else {
		tagGroup.TagGroupTagId = tag_group_tag_id
		tagGroup.TagGroupTag.ID = tag_group_tag_id
	}
	for idx, tag := range tagGroup.Tags {
		var found models.Tag

		found, _ = gorm.G[models.Tag](db).Where("name = ?", tag.Name).First(ctx)
		if found.ID != 0 {
			tagGroup.Tags[idx].ID = found.ID
		}
	}
}

func RenameTags(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RenameTags")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var scenes []models.Scene
	db.Find(&scenes)

	for i := range scenes {
		currentTags := make([]models.Tag, 0)
		db.Model(&scenes[i]).Association("Tags").Find(&currentTags)

		newTags := make([]models.Tag, 0)
		for j := range currentTags {
			nt := models.Tag{Name: models.ConvertTag(ctx, currentTags[j].Name)}
			if nt.Name != "" {
				if got, err := gorm.G[models.Tag](db).Where("name = ?", nt.Name).First(ctx); err == nil {
					nt = got
				} else if errors.Is(err, gorm.ErrRecordNotFound) {
					_ = gorm.G[models.Tag](db).Create(ctx, &nt)
				}
				newTags = append(newTags, nt)
			}
		}

		diffs := deep.Equal(currentTags, newTags)
		if len(diffs) > 0 {
			for j := range currentTags {
				db.Model(&scenes[i]).Association("Tags").Delete(&currentTags[j])
			}

			for j := range newTags {
				db.Model(&scenes[i]).Association("Tags").Append(&newTags[j])
			}
		}

	}
}

func RestoreExternalRefs(ctx context.Context, extRefs []models.ExternalReference, overwrite bool, extRefSubset string, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreExternalRefs")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring External References")

	addedCnt := 0
	lastMessage := time.Now()
	for idx, extRef := range extRefs {
		if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
			tlog.InfoContext(ctx, "Restored External References", "current", idx, "total", len(extRefs))
			lastMessage = time.Now()
		}

		// if we specified a filter check if we should import
		switch extRefSubset {
		case "manual_matched":
			if !strings.HasPrefix(extRef.ExternalSource, "alternate scene") {
				continue
			}
			skip := true
			for _, link := range extRef.XbvrLinks {
				if link.MatchType == 99999 {
					skip = false
				}
			}
			if skip {
				continue
			}
		case "deleted_match":
			if !strings.HasPrefix(extRef.ExternalSource, "alternate scene") {
				continue
			}
			skip := true
			for _, link := range extRef.XbvrLinks {
				if link.MatchType == -1 && link.InternalNameId == "deleted" {
					skip = false
				}
			}
			if skip {
				continue
			}
		}
		var found models.ExternalReference
		found, _ = gorm.G[models.ExternalReference](db).Preload("XbvrLinks", nil).Where("external_source = ? AND external_id = ?", extRef.ExternalSource, extRef.ExternalId).First(ctx)

		if found.ID == 0 || overwrite {
			extRef.ID = found.ID // use the Id from the existing db record or 0
			updatedLinks := []models.ExternalReferenceLink{}
			for idx, link := range extRef.XbvrLinks {
				if found.ID != 0 {
					// get the existing ID so we don't add a new, duplicate link
					for _, existingLink := range found.XbvrLinks {
						if existingLink.InternalTable == link.InternalTable && existingLink.InternalNameId == link.InternalNameId {
							extRef.XbvrLinks[idx].ID = existingLink.ID
						}
					}
				}
				switch link.InternalTable {
				//				case "sites":
				//					extRef.XbvrLinks[idx].InternalDbId = link.InternalNameId
				case "scenes":
					if link.InternalNameId != "deleted" {
						// if the name is deleted, we don't need the scene id
						var scene models.Scene
						scene.GetIfExist(ctx, link.InternalNameId)
						if scene.ID == 0 {
							continue
						}
						extRef.XbvrLinks[idx].InternalDbId = scene.ID
					}
				case "actors":
					var actor models.Actor
					actor, _ = gorm.G[models.Actor](db).Where("name = ?", link.InternalNameId).First(ctx)
					if actor.ID == 0 {
						continue
					}
					extRef.XbvrLinks[idx].InternalDbId = actor.ID
				}
				extRef.XbvrLinks[idx].ExternalReferenceID = extRef.ID
				extRef.XbvrLinks[idx].ExternalSource = extRef.ExternalSource
				extRef.XbvrLinks[idx].ExternalId = extRef.ExternalId
				updatedLinks = append(updatedLinks, extRef.XbvrLinks[idx])
			}
			extRef.XbvrLinks = updatedLinks

			if found.ID == 0 { // id = 0 is a new record
				models.SaveWithRetry(ctx, db, &extRef)
				addedCnt++
			} else {
				if overwrite {
					models.SaveWithRetry(ctx, db, &extRef)
					addedCnt++
				}
			}
		} else {
			if found.ID != 0 && !overwrite {
				// only add new links to existing extref
				linksAdded := false
				for _, newLink := range extRef.XbvrLinks {
					linkFound := false
					for _, existinglink := range found.XbvrLinks {
						if existinglink.InternalTable == newLink.InternalTable && existinglink.InternalNameId == newLink.InternalNameId {
							linkFound = true
						}
					}
					if !linkFound {
						switch newLink.InternalTable {
						//				case "sites":
						//					extRef.XbvrLinks[idx].InternalDbId = link.InternalNameId
						case "scenes":
							var scene models.Scene
							scene.GetIfExist(ctx, newLink.InternalNameId)
							if scene.ID == 0 {
								continue
							}
							newLink.InternalDbId = scene.ID
						case "actors":
							var actor models.Actor
							actor, _ = gorm.G[models.Actor](db).Where("name = ?", newLink.InternalNameId).First(ctx)
							if actor.ID == 0 {
								continue
							}
							newLink.InternalDbId = actor.ID
						}
						newLink.ExternalReferenceID = found.ID
						newLink.ExternalSource = found.ExternalSource
						newLink.ExternalId = found.ExternalId
						found.XbvrLinks = append(found.XbvrLinks, newLink)
						linksAdded = true
					}
				}
				if linksAdded {
					models.SaveWithRetry(ctx, db, &found)
				}
			}
		}
	}
	externalreference.UpdateAllPerformerData(ctx)
	tlog.InfoContext(ctx, "External References restored", "count", addedCnt)
}

func RestoreActors(ctx context.Context, actorList []models.Actor, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreActors")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring Actors")

	updatedCnt := 0
	lastMessage := time.Now()

	for cnt, bundleActor := range actorList {
		if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
			tlog.InfoContext(ctx, "Processing actors", "current", cnt, "total", len(actorList))
			lastMessage = time.Now()
		}
		var actor models.Actor
		db.Where("name = ?", bundleActor.Name).Find(&actor)
		if actor.ID != 0 {
			if overwrite || actor.ImageUrl == "" {
				actor.ImageUrl = bundleActor.ImageUrl
			}
			if overwrite || actor.ImageArr == "" {
				actor.ImageArr = bundleActor.ImageArr
			}
			if overwrite || actor.StarRating == 0 {
				actor.StarRating = bundleActor.StarRating
			}
			if overwrite || actor.Favourite {
				actor.Favourite = bundleActor.Favourite
			}
			if overwrite || actor.Watchlist {
				actor.Watchlist = bundleActor.Watchlist
			}
			if overwrite || actor.BirthDate.IsZero() {
				actor.BirthDate = bundleActor.BirthDate
			}
			if overwrite || actor.Nationality == "" {
				actor.Nationality = bundleActor.Nationality
			}
			if overwrite || actor.Ethnicity == "" {
				actor.Ethnicity = bundleActor.Ethnicity
			}
			if overwrite || actor.EyeColor == "" {
				actor.EyeColor = bundleActor.EyeColor
			}
			if overwrite || actor.HairColor == "" {
				actor.HairColor = bundleActor.HairColor
			}
			if overwrite || actor.Height == 0 {
				actor.Height = bundleActor.Height
			}
			if overwrite || actor.Weight == 0 {
				actor.Weight = bundleActor.Weight
			}
			if overwrite || actor.CupSize == "" {
				actor.CupSize = bundleActor.CupSize
			}
			if overwrite || actor.BandSize == 0 {
				actor.BandSize = bundleActor.BandSize
			}
			if overwrite || actor.WaistSize == 0 {
				actor.WaistSize = bundleActor.WaistSize
			}
			if overwrite || actor.HipSize == 0 {
				actor.HipSize = bundleActor.HipSize
			}
			if overwrite || actor.BreastType == "" {
				actor.BreastType = bundleActor.BreastType
			}
			if overwrite || actor.StartYear == 0 {
				actor.StartYear = bundleActor.StartYear
			}
			if overwrite || actor.EndYear == 0 {
				actor.EndYear = bundleActor.EndYear
			}
			if overwrite || actor.Tattoos == "" {
				actor.Tattoos = bundleActor.Tattoos
			}
			if overwrite || actor.Piercings == "" {
				actor.Piercings = bundleActor.Piercings
			}
			if overwrite || actor.Biography == "" {
				actor.Biography = bundleActor.Biography
			}
			if overwrite || actor.Aliases == "" {
				actor.Aliases = bundleActor.Aliases
			}
			if overwrite || actor.Gender == "" {
				actor.Gender = bundleActor.Gender
			}
			if overwrite || actor.BreastType == "" {
				actor.URLs = bundleActor.URLs
			}
			updatedCnt += 1
			actor.Save(ctx)
		}
	}
	tlog.InfoContext(ctx, "Updated actors", "updated", updatedCnt, "total", len(actorList))
}

func RestoreActionActors(ctx context.Context, actionActorsList []BackupActionActor, overwrite bool, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreActionActors")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring Actor Edits")

	addedCnt := 0
	lastMessage := time.Now()
	for cnt, actions := range actionActorsList {
		if time.Since(lastMessage) > time.Duration(config.Config.Advanced.ProgressTimeInterval)*time.Second {
			tlog.InfoContext(ctx, "Processing actor edits", "current", cnt, "total", len(actionActorsList))
			lastMessage = time.Now()
		}

		if overwrite {
			if len(actions.ActionActors) > 0 {
				_, err := gorm.G[models.ActionActor](db).Where("actor_name = ?", actions.ActorName).Delete(ctx)
				if err != nil {
					tlog.InfoContext(ctx, "Eror deleteing actor edits")
				}
			}
		} else {
			var existingAction models.ActionActor
			var actor models.Actor
			actor.GetIfExist(ctx, actions.ActorName)
			existingAction, _ = gorm.G[models.ActionActor](db).Where("actor_id = ?", actor.ID).First(ctx)
			if existingAction.ID > 0 {
				tlog.InfoContext(ctx, "Actions already exist, cannot add new actions, use Overwrite+New", "actor", actions.ActorName)
				continue
			}

		}
		for _, action := range actions.ActionActors {
			var actor models.Actor
			actor.GetIfExist(ctx, actions.ActorName)
			action.ID = 0
			action.ActorID = actor.ID
			models.SaveWithRetry(ctx, db, &action)
		}
		addedCnt++
	}
	tlog.InfoContext(ctx, "Actors with edits restored", "count", addedCnt)
}
func RestoreKvs(ctx context.Context, kvs []models.KV, bundlePassword string, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RestoreKvs")
	defer span.End()
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Restoring System Config")

	for _, kv := range kvs {
		if IsEncryptedBundleValue(ctx, kv.Value) {
			plain, err := DecryptBundleSecret(ctx, bundlePassword, kv.Value)
			if err != nil {
				tlog.WarnContext(ctx, "Skipping setting", "key", kv.Key, "error", err)
				continue
			}
			kv.Value = plain
		}
		// unencrypted values restore as-is — unencrypted bundles are
		// fully supported
		models.SaveWithRetry(ctx, db, &kv)
	}

	tlog.InfoContext(ctx, "System Config Restored")
}

// protectCredentialKVs encrypts credential-bearing KV values with the
// user-supplied bundle password for export. Credential entries are never
// dropped and never exported in plaintext: a password is mandatory, and an
// error is returned when credentials are present but no password was given.
func protectCredentialKVs(ctx context.Context, kvs []models.KV, bundlePassword string) (ret1 []models.KV, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.protectCredentialKVs")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	out := make([]models.KV, 0, len(kvs))
	for _, kv := range kvs {
		if !IsCredentialKVKey(ctx, kv.Key) {
			out = append(out, kv)
			continue
		}
		if bundlePassword == "" {
			return nil, errors.New("bundle password required to export credential settings")
		}
		enc, err := EncryptBundleSecret(ctx, bundlePassword, kv.Value)
		if err != nil {
			return nil, fmt.Errorf("cannot encrypt credential setting %q: %w", kv.Key, err)
		}
		kv.Value = enc
		out = append(out, kv)
	}
	return out, nil
}

func CountTags(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CountTags")
	defer span.End()
	var tag models.Tag
	tag.CountTags(ctx)

	var actor models.Actor
	actor.CountActorTags(ctx)
}

func FindSite(ctx context.Context, sites []models.Site, scraperId string) int {
	ctx, span := XBVRTrace.Start(ctx, "tasks.FindSite")
	defer span.End()
	for i, site := range sites {
		if scraperId == site.ID {
			return i
		}
	}
	return -1
}

func GetScraperId(ctx context.Context, sceneId string, db *gorm.DB) string {
	ctx, span := XBVRTrace.Start(ctx, "tasks.GetScraperId")
	defer span.End()
	var scene models.Scene
	scene, _ = gorm.G[models.Scene](db).Where("scene_id = ?", sceneId).First(ctx)
	return scene.ScraperId
}

func CheckCuepoint(ctx context.Context, cuepoints []models.SceneCuepoint, findCuepoint models.SceneCuepoint) (int, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CheckCuepoint")
	defer span.End()
	for i, cuepoint := range cuepoints {
		if cuepoint.TimeStart == findCuepoint.TimeStart {
			if cuepoint.Name == findCuepoint.Name {
				return i, true
			} else {
				return i, false
			}
		}
	}
	return -1, false
}
func CheckFiles(ctx context.Context, files []models.File, findFiles models.File) (int, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CheckFiles")
	defer span.End()
	for i, file := range files {
		if file.Filename == findFiles.Filename && file.Path == findFiles.Path {
			return i, true
		}
	}
	return -1, false
}
func CheckHistory(ctx context.Context, historyList []models.History, findHistory models.History) (int, bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.CheckHistory")
	defer span.End()
	for i, historyEntry := range historyList {
		if historyEntry.TimeStart == findHistory.TimeStart {
			return i, true
		}
	}
	return -1, false
}
func FindNewVolumeId(ctx context.Context, volumes []models.Volume, path string) int {
	ctx, span := XBVRTrace.Start(ctx, "tasks.FindNewVolumeId")
	defer span.End()
	for _, vol := range volumes {
		if strings.HasPrefix(path, vol.Path) {
			return int(vol.ID)
		}
	}
	return -1
}

func UpdateSceneStatus(ctx context.Context, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.UpdateSceneStatus")
	defer span.End()
	// Update scene statuses
	tlog := slog.With("task", "scrape")
	tlog.InfoContext(ctx, "Update status of Scenes")

	// iterate IDs and load each scene individually instead of materializing
	// the entire scenes table at once
	var ids []uint
	db.Model(&models.Scene{}).Pluck("id", &ids)

	for i, id := range ids {
		if got, err := gorm.G[models.Scene](db).Where("id = ?", id).First(ctx); err == nil {
			got.UpdateStatus(ctx)
		}
		if (i % 70) == 0 {
			tlog.InfoContext(ctx, "Update status of Scenes", "current", i+1, "total", len(ids))
		}
	}
}

func downloadBundle(ctx context.Context, url string) (ret1 string, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.downloadBundle")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	// Get the response; the SSRF-safe transport re-validates redirect targets
	client := &http.Client{Timeout: 5 * time.Minute, Transport: common.SSRFSafeTransport{}}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	// Check for a successful response
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download failed: HTTP status %d", resp.StatusCode)
	}

	// Read the response body
	body, err := ioutil.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	return string(body), nil
}
