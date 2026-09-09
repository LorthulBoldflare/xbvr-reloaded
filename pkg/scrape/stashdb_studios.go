package scrape

import (
	"context"
	"errors"
	. "github.com/xbapps/xbvr/pkg/otel"
	"strings"

	"github.com/mozillazg/go-slugify"
	"github.com/thoas/go-funk"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/externalreference"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

func StashStudio(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, scraper string, name string, limitScraping bool, stashGuid string, masterSiteId string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.StashStudio")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	defer wg.Done()
	commonDb, _ := models.GetCommonDB(ctx)
	stashGuid = strings.TrimPrefix(stashGuid, "https://stashdb.org/studios/")

	scraperID := scraper
	siteID := name
	logScrapeStart(ctx, scraperID, siteID)

	if singleSceneURL != "" {
		stashGuid := strings.TrimPrefix(strings.ToLower(singleSceneURL), "https://stashdb.org/scenes/")
		stashScene := GetSceneFromStash(ctx, stashGuid)
		if stashScene.ID != "" {
			sc := processScrapedScene(ctx, stashScene, "", commonDb)
			out <- sc
		}
	} else {
		scenes := getStashdbScenes(ctx, stashGuid, "", "", limitScraping)
		for _, stashScene := range scenes.Data.QueryScenes.Scenes {
			if !funk.ContainsString(knownScenes, "https://stashdb.org/scenes/"+stashScene.ID) {
				sc := processScrapedScene(ctx, stashScene, masterSiteId, commonDb)
				out <- sc
			}
		}
	}

	if updateSite {
		updateSiteLastUpdate(ctx, scraperID)
	}
	logScrapeFinished(ctx, scraperID, siteID)
	return nil
}
func processScrapedScene(ctx context.Context, stashScene models.StashScene, masterSiteId string, commonDb *gorm.DB) models.ScrapedScene {
	ctx, span := XBVRTrace.Start(ctx, "scrape.processScrapedScene")
	defer span.End()
	var scene models.Scene
	scene.GetIfExist(ctx, "stash-"+stashScene.ID)

	sc := models.ScrapedScene{}
	sc.MasterSiteId = masterSiteId
	sc.ScraperID = slugify.Slugify(stashScene.Studio.Name) + "-stashdb"
	sc.SceneType = "2D"
	sc.Studio = stashScene.Studio.Name
	if stashScene.Studio.Parent.Name != "" {
		sc.Studio = stashScene.Studio.Parent.Name
	}
	sc.Site = stashScene.Studio.Name + " (Stash)"
	sc.HomepageURL = "https://stashdb.org/scenes/" + stashScene.ID
	sc.SceneID = "stash-" + stashScene.ID

	for _, urldata := range stashScene.URLs {
		if urldata.Type == "STUDIO" {
			sc.MembersUrl = urldata.URL
			continue
		}
	}
	sc.Released = stashScene.Date
	sc.Title = stashScene.Title
	sc.Synopsis = stashScene.Details
	if len(stashScene.Images) > 0 {
		sc.Covers = append(sc.Covers, stashScene.Images[0].URL)
	}

	for _, tag := range stashScene.Tags {
		sc.Tags = append(sc.Tags, tag.Name)
		if tag.Name == "Virtual Reailty" || tag.Name == "VR" {
			sc.SceneType = "VR"
		}
	}

	// Cast
	sc.ActorDetails = make(map[string]models.ActorDetails)
	for _, model := range stashScene.Performers {
		modelName := model.Performer.Name
		if model.Performer.Disambiguation != "" {
			modelName = model.Performer.Name + "(" + model.Performer.Disambiguation + ")"
		}
		sc.Cast = append(sc.Cast, modelName)

		actorName := strings.Replace(modelName, ".", "", -1)
		tmpActor := models.Actor{Name: actorName}
		if got, err := gorm.G[models.Actor](commonDb).Where("name = ?", actorName).First(ctx); err == nil {
			tmpActor = got
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = gorm.G[models.Actor](commonDb).Create(ctx, &tmpActor)
			stashPerformer := GetStashPerformer(ctx, model.Performer.ID)
			externalreference.UpdateXbvrActor(ctx, stashPerformer.Data.Performer, tmpActor.ID)
		}
	}

	sc.Duration = stashScene.Duration / 60
	return sc
}

func init() {
	addStashScraper(context.Background(), "single_scene", "Stashdb - Other", "https://stashapp.cc/images/stash.svg", "", "")
	var scrapers config.ScraperList
	scrapers.Load(context.Background())
	for _, scraper := range scrapers.XbvrScrapers.StashDbScrapers {
		addStashScraper(context.Background(), slugify.Slugify(scraper.Name), scraper.Name, scraper.AvatarUrl, scraper.URL, scraper.MasterSiteId)
	}
	for _, scraper := range scrapers.CustomScrapers.StashDbScrapers {
		addStashScraper(context.Background(), slugify.Slugify(scraper.Name), scraper.Name, scraper.AvatarUrl, scraper.URL, scraper.MasterSiteId)
	}
}
func addStashScraper(ctx context.Context, id string, name string, avatarURL string, stashGuid string, masterSiteId string) {
	ctx, span := XBVRTrace.Start(ctx, "scrape.addStashScraper")
	defer span.End()
	if masterSiteId == "" {
		registerScraper(id+"-stashdb", name+" (Stashdb)", avatarURL, "stashdb.org", func(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) error {
			return StashStudio(ctx, wg, updateSite, knownScenes, out, singleSceneURL, singeScrapeAdditionalInfo, id, name, limitScraping, stashGuid, masterSiteId)
		})
	} else {
		registerAlternateScraper(id+"-stashdb", name+" (Stashdb)", avatarURL, "stashdb.org", masterSiteId, func(ctx context.Context, wg *models.ScrapeWG, updateSite bool, knownScenes []string, out chan<- models.ScrapedScene, singleSceneURL string, singeScrapeAdditionalInfo string, limitScraping bool) error {
			return StashStudio(ctx, wg, updateSite, knownScenes, out, singleSceneURL, singeScrapeAdditionalInfo, id, name, limitScraping, stashGuid, masterSiteId)
		})
	}
}

func getStashdbScenes(ctx context.Context, studioId string, parentId string, tagId string, limitScraping bool) QueryScenesResult {
	ctx, span := XBVRTrace.Start(ctx, "scrape.getStashdbScenes")
	defer span.End()
	const count = 25
	page := 1
	var sceneList QueryScenesResult
	var nextList QueryScenesResult
	var variables string
	if parentId != "" {
		variables = getParentSceneQueryVariable(ctx, parentId, tagId, page, count)
	} else {
		variables = getStudioSceneQueryVariable(ctx, studioId, page, count)
	}
	sceneList = GetScenePage(ctx, variables)
	nextList = sceneList
	for limitScraping == false &&
		len(nextList.Data.QueryScenes.Scenes) > 0 &&
		len(sceneList.Data.QueryScenes.Scenes) < sceneList.Data.QueryScenes.Count {
		page += 1
		if parentId != "" {
			variables = getParentSceneQueryVariable(ctx, parentId, tagId, page, count)
		} else {
			variables = getStudioSceneQueryVariable(ctx, studioId, page, count)
		}
		nextList = GetScenePage(ctx, variables)
		sceneList.Data.QueryScenes.Scenes = append(sceneList.Data.QueryScenes.Scenes, nextList.Data.QueryScenes.Scenes...)
	}
	return sceneList
}
