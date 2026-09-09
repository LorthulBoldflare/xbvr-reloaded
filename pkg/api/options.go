package api

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/go-resty/resty/v2"
	"github.com/mcuadros/go-version"
	"github.com/pkg/errors"
	"github.com/putdotio/go-putio"
	"github.com/tidwall/gjson"
	. "github.com/xbapps/xbvr/pkg/otel"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/oauth2"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/scrape"
	"github.com/xbapps/xbvr/pkg/tasks"
)

type NewVolumeRequest struct {
	Type  string `json:"type"`
	Path  string `json:"path"`
	Token string `json:"token"`
}

type VersionCheckResponse struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	UpdateNotify   bool   `json:"update_notify"`
}

type RequestSaveOptionsWeb struct {
	TagSort              string `json:"tagSort"`
	SceneHidden          bool   `json:"sceneHidden"`
	SceneWatchlist       bool   `json:"sceneWatchlist"`
	SceneFavourite       bool   `json:"sceneFavourite"`
	SceneWishlist        bool   `json:"sceneWishlist"`
	SceneWatched         bool   `json:"sceneWatched"`
	SceneEdit            bool   `json:"sceneEdit"`
	SceneDuration        bool   `json:"sceneDuration"`
	SceneCuepoint        bool   `json:"sceneCuepoint"`
	ShowHspFile          bool   `json:"showHspFile"`
	ShowSubtitlesFile    bool   `json:"showSubtitlesFile"`
	SceneTrailerlist     bool   `json:"sceneTrailerlist"`
	ShowScriptHeatmap    bool   `json:"showScriptHeatmap"`
	ShowAllHeatmaps      bool   `json:"showAllHeatmaps"`
	ShowOpenInNewWindow  bool   `json:"showOpenInNewWindow"`
	UpdateCheck          bool   `json:"updateCheck"`
	IsAvailOpacity       int    `json:"isAvailOpacity"`
	SceneCardAspectRatio string `json:"sceneCardAspectRatio"`
	SceneCardScaleToFit  bool   `json:"sceneCardScaleToFit"`
	ActorCardAspectRatio string `json:"actorCardAspectRatio"`
	ActorCardScaleToFit  bool   `json:"actorCardScaleToFit"`
}

type RequestSaveOptionsAdvanced struct {
	ShowInternalSceneId          bool   `json:"showInternalSceneId"`
	ShowHSPApiLink               bool   `json:"showHSPApiLink"`
	ShowSceneSearchField         bool   `json:"showSceneSearchField"`
	ScraperProxy                 string `json:"scraperProxy"`
	StashApiKey                  string `json:"stashApiKey"`
	ScrapeActorAfterScene        bool   `json:"scrapeActorAfterScene"`
	UseImperialEntry             bool   `json:"useImperialEntry"`
	LinkScenesAfterSceneScraping bool   `json:"linkScenesAfterSceneScraping"`
	UseAltSrcInFileMatching      bool   `json:"useAltSrcInFileMatching"`
	UseAltSrcInScriptFilters     bool   `json:"useAltSrcInScriptFilters"`
	AutoLimitScraping            bool   `json:"autoLimitScraping"`
	// IgnoreReleasedBefore is decoded as a string because the two UIs send
	// different shapes: the old UI posts a JS Date (RFC3339) or null, the web
	// UI posts a date-only "2006-01-02" or "". A time.Time field would fail
	// the whole decode on the web UI's value and silently abort the save.
	IgnoreReleasedBefore string `json:"ignoreReleasedBefore"`
	// PublicURL is a pointer so absent = unchanged: the old UI saves this
	// section without the field and must not clear the configured value.
	PublicURL *string `json:"publicUrl"`
}

// parseIgnoreReleasedBefore accepts RFC3339 (old UI) or date-only
// "2006-01-02" (web UI); empty or unparseable values mean "cleared" and
// return the zero time.
func parseIgnoreReleasedBefore(ctx context.Context, s string) time.Time {
	ctx, span := XBVRTrace.Start(ctx, "api.parseIgnoreReleasedBefore")
	defer span.End()
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t
	}
	return time.Time{}
}

type RequestSaveOptionsFunscripts struct {
	ScrapeFunscripts bool `json:"scrapeFunscripts"`
}
type RequestSaveOptionsDLNA struct {
	Enabled      bool     `json:"enabled"`
	ServiceName  string   `json:"name"`
	ServiceImage string   `json:"image"`
	AllowedIP    []string `json:"allowedIp"`
}

type RequestSaveOptionsDeoVR struct {
	Enabled                 bool   `json:"enabled"`
	AuthEnabled             bool   `json:"auth_enabled"`
	Username                string `json:"username"`
	Password                string `json:"password"`
	RemoteEnabled           bool   `json:"remote_enabled"`
	TrackWatchTime          bool   `json:"track_watch_time"`
	RenderHeatmaps          bool   `json:"render_heatmaps"`
	AllowFileDeletes        bool   `json:"allow_file_deletes"`
	AllowRatingUpdates      bool   `json:"allow_rating_updates"`
	AllowFavoriteUpdates    bool   `json:"allow_favorite_updates"`
	AllowHspData            bool   `json:"allow_hsp_data"`
	AllowTagUpdates         bool   `json:"allow_tag_updates"`
	AllowCuepointUpdates    bool   `json:"allow_cuepoint_updates"`
	AllowWatchlistUpdates   bool   `json:"allow_watchlist_updates"`
	MultitrackCuepoints     bool   `json:"multitrack_cuepoints"`
	VideoSortSeq            string `json:"video_sort_seq"`
	ScriptSortSeq           string `json:"script_sort_seq"`
	SubtitleSortSeq         string `json:"subtitle_sort_seq"`
	MultitrackCastCuepoints bool   `json:"multitrack_cast_cuepoints"`
	RetainNonHSPCuepoints   bool   `json:"retain_non_hsp_cuepoints"`
}

type RequestSaveOptionsPreviews struct {
	Enabled       bool    `json:"enabled"`
	StartTime     int     `json:"startTime"`
	SnippetLength float64 `json:"snippetLength"`
	SnippetAmount int     `json:"snippetAmount"`
	Resolution    int     `json:"resolution"`
	ExtraSnippet  bool    `json:"extraSnippet"`
	Regenerate    bool    `json:"regenerate"`
}

type GetStateResponse struct {
	CurrentState config.ObjectState  `json:"currentState"`
	Config       config.ObjectConfig `json:"config"`
	Scrapers     []models.Scraper    `json:"scrapers"`
}

type GetSearchStateResponse struct {
	DocumentCount uint64 `json:"documentCount"`
	InProgress    bool   `json:"inProgress"`
}

type GetFunscriptCountResponse struct {
	Total   int64 `json:"total"`
	Updated int64 `json:"updated"`
}

type RequestSaveOptionsTaskSchedule struct {
	RescrapeEnabled      bool `json:"rescrapeEnabled"`
	RescrapeHourInterval int  `json:"rescrapeHourInterval"`
	RescrapeUseRange     bool `json:"rescrapeUseRange"`
	RescrapeMinuteStart  int  `json:"rescrapeMinuteStart"`
	RescrapeHourStart    int  `json:"rescrapeHourStart"`
	RescrapeHourEnd      int  `json:"rescrapeHourEnd"`
	RescrapeStartDelay   int  `json:"rescrapeStartDelay"`
	RescanEnabled        bool `json:"rescanEnabled"`
	RescanHourInterval   int  `json:"rescanHourInterval"`
	RescanUseRange       bool `json:"rescanUseRange"`
	RescanMinuteStart    int  `json:"rescanMinuteStart"`
	RescanHourStart      int  `json:"rescanHourStart"`
	RescanHourEnd        int  `json:"rescanHourEnd"`
	RescanStartDelay     int  `json:"rescanStartDelay"`
	PreviewEnabled       bool `json:"previewEnabled"`
	PreviewHourInterval  int  `json:"previewHourInterval"`
	PreviewUseRange      bool `json:"previewUseRange"`
	PreviewMinuteStart   int  `json:"previewMinuteStart"`
	PreviewHourStart     int  `json:"previewHourStart"`
	PreviewHourEnd       int  `json:"previewHourEnd"`
	PreviewStartDelay    int  `json:"previewStartDelay"`

	ActorRescrapeEnabled      bool `json:"actorRescrapeEnabled"`
	ActorRescrapeHourInterval int  `json:"actorRescrapeHourInterval"`
	ActorRescrapeUseRange     bool `json:"actorRescrapeUseRange"`
	ActorRescrapeMinuteStart  int  `json:"actorRescrapeMinuteStart"`
	ActorRescrapeHourStart    int  `json:"actorRescrapeHourStart"`
	ActorRescrapeHourEnd      int  `json:"actorRescrapeHourEnd"`
	ActorRescrapeStartDelay   int  `json:"actorRescrapeStartDelay"`

	StashdbRescrapeEnabled      bool `json:"stashdbRescrapeEnabled"`
	StashdbRescrapeHourInterval int  `json:"stashdbRescrapeHourInterval"`
	StashdbRescrapeUseRange     bool `json:"stashdbRescrapeUseRange"`
	StashdbRescrapeMinuteStart  int  `json:"stashdbRescrapeMinuteStart"`
	StashdbRescrapeHourStart    int  `json:"stashdbRescrapeHourStart"`
	StashdbRescrapeHourEnd      int  `json:"stashdbRescrapeHourEnd"`
	StashdbRescrapeStartDelay   int  `json:"stashdbRescrapeStartDelay"`

	LinkScenesEnabled      bool `json:"linkScenesEnabled"`
	LinkScenesHourInterval int  `json:"linkScenesHourInterval"`
	LinkScenesUseRange     bool `json:"linkScenesUseRange"`
	LinkScenesMinuteStart  int  `json:"linkScenesMinuteStart"`
	LinkScenesHourStart    int  `json:"linkScenesHourStart"`
	LinkScenesHourEnd      int  `json:"linkScenesHourEnd"`
	LinkScenesStartDelay   int  `json:"linkScenesStartDelay"`
}
type RequestSaveSiteMatchParams struct {
	SiteId      string                   `json:"site"`
	MatchParams models.AltSrcMatchParams `json:"match_params"`
}

type RequestCuepointsResponse struct {
	Positions []string `json:"positions"`
	Actions   []string `json:"actions"`
}
type RequestSCustomSiteCreate struct {
	Url          string `json:"scraperUrl"`
	Name         string `json:"scraperName"`
	Avatar       string `json:"scraperAvatar"`
	Company      string `json:"scraperCompany"`
	MasterSiteId string `json:"masterSiteId"`
}

type GetStorageResponse struct {
	Volumes           []models.Volume       `json:"volumes"`
	MatchOhash        bool                  `json:"match_ohash"`
	VideoExt          []string              `json:"video_ext"`
	ForbiddenVideoExt []string              `json:"forbidden_video_ext"`
	DefaultVideoExt   []string              `json:"default_video_ext"`
	Webhooks          config.WebhooksConfig `json:"webhooks"`
}
type RequestSaveOptionsStorage struct {
	MatchOhash bool                  `json:"match_ohash"`
	VideoExt   []string              `json:"video_ext"`
	Webhooks   config.WebhooksConfig `json:"webhooks"`
}

type RequestSaveCollectorConfig struct {
	DomainKey string                          `json:"domain_key"`
	Headers   []scrape.ScrapeHttpKeyValue     `json:"headers"`
	Cookies   []scrape.ScrapeHttpCookieDetail `json:"cookies"`
	Body      string                          `json:"body"`
	Other     []scrape.ScrapeHttpKeyValue     `json:"other"`
}

type ConfigResource struct{}

func (i ConfigResource) WebService() *restful.WebService {
	tags := []string{"Options"}

	ws := new(restful.WebService)

	ws.Path("/api/options").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("/version-check").To(i.versionCheck).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/mcp-token").To(i.getMCPToken).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/state").To(i.getState).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/state/activity").To(i.getActivity).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ActivityResponse{}))

	ws.Route(ws.GET("/state/search").To(i.getSearchState).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Sites" section endpoints
	ws.Route(ws.GET("/sites").To(i.listSites).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/sites/{site}").To(i.toggleSite).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/sites/subscribed/{site}").To(i.toggleSubscribed).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/sites/limit_scraping/{site}").To(i.toggleLimitScraping).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/sites/toggle_field").To(i.bulkToggleSiteField).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/sites/scrape_stash/{site}").To(i.toggleScrapeStash).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/scraper/force-site-update").To(i.forceSiteUpdate).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/scraper/delete-scenes").To(i.deleteScenes).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/site/match_params/{site}").To(i.siteMatchParams).
		Metadata(restfulspec.KeyOpenAPITags, tags))
	ws.Route(ws.POST("/site/save_match_params").To(i.saveSiteMatchParams).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Storage" section endpoints
	ws.Route(ws.GET("/storage").To(i.listStorage).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/storage").To(i.addStorage).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.DELETE("/storage/{storage-id}").To(i.removeStorage).
		Param(ws.PathParameter("storage-id", "Storage ID").DataType("int")).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.PUT("/storage").To(i.saveOptionsStorage).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "DLNA" section endpoints
	ws.Route(ws.PUT("/interface/dlna").To(i.saveOptionsDLNA).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Web UI" section endpoints
	ws.Route(ws.PUT("/interface/deovr").To(i.saveOptionsDeoVR).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Web UI" section endpoints
	ws.Route(ws.PUT("/interface/web").To(i.saveOptionsWeb).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Web Advanced UI options" section endpoints
	ws.Route(ws.PUT("/interface/advanced").To(i.saveOptionsAdvanced).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Web Advanced UI options" section endpoints
	ws.Route(ws.PUT("/funscripts").To(i.saveOptionsFunscripts).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Cache" section endpoints
	ws.Route(ws.DELETE("/cache/reset/{cache}").To(i.resetCache).
		Param(ws.PathParameter("cache", "Cache to reset - possible choices are `images`, `previews`, and `searchIndex`").DataType("string")).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Previews" section endpoints
	ws.Route(ws.PUT("/previews").To(i.saveOptionsPreviews).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/previews/test").To(i.generateTestPreview).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Funscripts" section endpoints
	ws.Route(ws.GET("/funscripts/count").To(i.getFunscriptsCount).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/task-schedule").To(i.saveOptionsTaskSchedule).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Cuepoints section endpoints"
	ws.Route(ws.GET("/cuepoints").To(i.getDefaultCuepoints).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Cuepoints section endpoints"
	ws.Route(ws.PUT("/custom-sites/create").To(i.createCustomSite).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	// "Collector Config endpoints"
	ws.Route(ws.GET("/collector-config-list").To(i.getCollectorConfigs))
	ws.Route(ws.POST("/save-collector-config").To(i.saveCollectorConfigs))
	ws.Route(ws.DELETE("/delete-collector-config").To(i.deleteCollectorConfig))

	return ws
}

func (i ConfigResource) versionCheck(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.versionCheck")
	defer span.End()
	out := VersionCheckResponse{LatestVersion: common.CurrentVersion, CurrentVersion: common.CurrentVersion, UpdateNotify: false}

	if config.Config.Web.UpdateCheck && common.CurrentVersion != "CURRENT" {
		r, err := resty.New().R().
			SetHeader("User-Agent", "XBVR/"+common.CurrentVersion).
			SetHeader("Accept", "application/vnd.github.v3+json").
			Get("https://api.github.com/repos/LorthulBoldflare/xbvr-reloaded/releases/latest")
		if err != nil || r.StatusCode() != 200 {
			resp.WriteHeaderAndEntity(http.StatusOK, out)
			return
		}

		out.LatestVersion = gjson.Get(r.String(), "tag_name").String()

		// Decide if UI notification is needed
		if version.Compare(common.CurrentVersion, out.LatestVersion, "<") {
			out.UpdateNotify = true
		}
	}

	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

// getMCPToken returns the derived MCP bearer token so the web UI can display
// it (Options -> Interface -> Advanced) for copy-pasting into MCP client
// configs. The token is a keyed hash of the UI credentials, not the raw
// password. Only reachable when UI auth is enabled: /mcp is not served
// otherwise, and this route is protected by apiAuthFilter like the rest of
// /api/*.
func (i ConfigResource) getMCPToken(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getMCPToken")
	defer span.End()
	if !common.IsUIAuthEnabled(ctx) {
		APIError(ctx, req, resp, http.StatusNotFound, fmt.Errorf("MCP endpoint is disabled (UI authentication is not enabled)"))
		return
	}
	resp.WriteHeaderAndEntity(http.StatusOK, map[string]string{"token": common.MCPToken(ctx)})
}

func (i ConfigResource) listSites(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.listSites")
	defer span.End()
	db, _ := models.GetDB(ctx)
	i.listSitesWithDB(ctx, req, resp, db)
}

func (i ConfigResource) toggleSite(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.toggleSite")
	defer span.End()
	i.toggleSiteField(ctx, req, resp, "IsEnabled")
}

func (i ConfigResource) toggleSubscribed(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.toggleSubscribed")
	defer span.End()
	i.toggleSiteField(ctx, req, resp, "Subscribed")
}

func (i ConfigResource) toggleLimitScraping(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.toggleLimitScraping")
	defer span.End()
	i.toggleSiteField(ctx, req, resp, "LimitScraping")
}

func (i ConfigResource) toggleScrapeStash(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.toggleScrapeStash")
	defer span.End()
	i.toggleSiteField(ctx, req, resp, "ScrapeStash")
}

// RequestBulkToggleSiteField toggles a boolean field on many sites in one
// call, replacing O(n) sequential single-site PUTs from the scrapers UI.
type RequestBulkToggleSiteField struct {
	Field string   `json:"field"`
	IDs   []string `json:"ids"`
}

func (i ConfigResource) bulkToggleSiteField(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.bulkToggleSiteField")
	defer span.End()
	var r RequestBulkToggleSiteField
	if err := req.ReadEntity(&r); err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	db, _ := models.GetDB(ctx)

	for _, id := range r.IDs {
		var site models.Site
		if err := site.GetIfExist(ctx, id); err != nil {
			slog.ErrorContext(ctx, "Site not found", "error", err)
			continue
		}
		switch r.Field {
		case "Subscribed":
			site.Subscribed = !site.Subscribed
			gorm.G[models.Scene](db).Where("scraper_id = ?", site.ID).Update(ctx, "is_subscribed", site.Subscribed)
		case "LimitScraping":
			site.LimitScraping = !site.LimitScraping
			gorm.G[models.Scene](db).Where("scraper_id = ?", site.ID).Update(ctx, "limit_scraping", site.LimitScraping)
		default:
			resp.WriteErrorString(http.StatusBadRequest, "unsupported field")
			return
		}
		site.Save(ctx)
	}

	i.listSitesWithDB(ctx, req, resp, db)
}

func (i ConfigResource) toggleSiteField(ctx context.Context, req *restful.Request, resp *restful.Response, field string) {
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.toggleSiteField")
	defer span.End()
	db, _ := models.GetDB(ctx)

	id := req.PathParameter("site")
	if id == "" {
		return
	}

	var site models.Site
	err := site.GetIfExist(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "Site not found", "error", err)
		return
	}
	switch field {
	case "IsEnabled":
		site.IsEnabled = !site.IsEnabled
	case "Subscribed":
		site.Subscribed = !site.Subscribed
		slog.InfoContext(ctx, "Toggling site subscription", "site", id, "subscribed", site.Subscribed)
		db.Model(&models.Scene{}).Where("scraper_id = ?", site.ID).Update("is_subscribed", site.Subscribed)
	case "LimitScraping":
		site.LimitScraping = !site.LimitScraping
		db.Model(&models.Scene{}).Where("scraper_id = ?", site.ID).Update("limit_scraping", site.LimitScraping)
	case "ScrapeStash":
		site.ScrapeStash = !site.ScrapeStash
		db.Model(&models.Scene{}).Where("scraper_id = ?", site.ID).Update("scrape_stash", site.ScrapeStash)
	}
	site.Save(ctx)

	i.listSitesWithDB(ctx, req, resp, db)
}

func (i ConfigResource) listSitesWithDB(ctx context.Context, req *restful.Request, resp *restful.Response, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.listSitesWithDB")
	defer span.End()
	var sites []models.Site
	switch db.Dialector.Name() {
	case "mysql":
		sites, _ = gorm.G[models.Site](db).Order("name asc").Find(ctx)
	case "sqlite":
		sites, _ = gorm.G[models.Site](db).Order("name COLLATE NOCASE asc").Find(ctx)
	}

	// Get all scene counts in a single query instead of N queries
	type SceneCount struct {
		ScraperID string
		Count     int
	}
	var sceneCounts []SceneCount
	db.Model(&models.Scene{}).Select("scraper_id, count(*) as count").Group("scraper_id").Scan(&sceneCounts)

	// Build a map for fast lookup
	countMap := make(map[string]int)
	for _, sc := range sceneCounts {
		countMap[sc.ScraperID] = sc.Count
	}

	// Build a set of scraper IDs for O(1) lookup
	scrapers := models.GetScrapers(ctx)
	scraperSet := make(map[string]bool)
	for _, scraper := range scrapers {
		scraperSet[scraper.ID] = true
	}

	for idx, site := range sites {
		sites[idx].HasScraper = scraperSet[site.ID]
		sites[idx].SceneCount = countMap[site.ID]
	}
	resp.WriteHeaderAndEntity(http.StatusOK, sites)
}

func (i ConfigResource) siteMatchParams(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.siteMatchParams")
	defer span.End()
	id := req.PathParameter("site")
	if id == "" {
		return
	}

	var site models.Site
	err := site.GetIfExist(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "Site not found", "error", err)
		return
	}

	var matchParams models.AltSrcMatchParams
	matchParams.UnmarshalParams(site.MatchingParams)
	resp.WriteHeaderAndEntity(http.StatusOK, matchParams)
}
func (i ConfigResource) saveSiteMatchParams(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveSiteMatchParams")
	defer span.End()
	var r RequestSaveSiteMatchParams
	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	var site models.Site
	err := site.GetIfExist(ctx, r.SiteId)
	if err != nil {
		slog.ErrorContext(ctx, "Site not found", "error", err)
		return
	}

	json, _ := json.Marshal(r.MatchParams)
	site.MatchingParams = string(json)
	site.Save(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, nil)
}

func (i ConfigResource) saveOptionsWeb(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsWeb")
	defer span.End()
	var r RequestSaveOptionsWeb
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Web.TagSort = r.TagSort
	config.Config.Web.SceneHidden = r.SceneHidden
	config.Config.Web.SceneWatchlist = r.SceneWatchlist
	config.Config.Web.SceneFavourite = r.SceneFavourite
	config.Config.Web.SceneWishlist = r.SceneWishlist
	config.Config.Web.SceneWatched = r.SceneWatched
	config.Config.Web.SceneEdit = r.SceneEdit
	config.Config.Web.SceneDuration = r.SceneDuration
	config.Config.Web.SceneCuepoint = r.SceneCuepoint
	config.Config.Web.ShowHspFile = r.ShowHspFile
	config.Config.Web.ShowSubtitlesFile = r.ShowSubtitlesFile
	config.Config.Web.SceneTrailerlist = r.SceneTrailerlist
	config.Config.Web.ShowScriptHeatmap = r.ShowScriptHeatmap
	config.Config.Web.ShowAllHeatmaps = r.ShowAllHeatmaps
	config.Config.Web.ShowOpenInNewWindow = r.ShowOpenInNewWindow
	config.Config.Web.UpdateCheck = r.UpdateCheck
	config.Config.Web.IsAvailOpacity = r.IsAvailOpacity
	config.Config.Web.SceneCardAspectRatio = r.SceneCardAspectRatio
	config.Config.Web.SceneCardScaleToFit = r.SceneCardScaleToFit
	config.Config.Web.ActorCardAspectRatio = r.ActorCardAspectRatio
	config.Config.Web.ActorCardScaleToFit = r.ActorCardScaleToFit
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) saveOptionsAdvanced(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsAdvanced")
	defer span.End()
	var r RequestSaveOptionsAdvanced
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Advanced.ShowInternalSceneId = r.ShowInternalSceneId
	config.Config.Advanced.ShowHSPApiLink = r.ShowHSPApiLink
	config.Config.Advanced.ShowSceneSearchField = r.ShowSceneSearchField
	if r.StashApiKey != config.RedactedSecret {
		config.Config.Advanced.StashApiKey = r.StashApiKey
	}
	config.Config.Advanced.ScraperProxy = r.ScraperProxy
	config.Config.Advanced.ScrapeActorAfterScene = r.ScrapeActorAfterScene
	config.Config.Advanced.UseImperialEntry = r.UseImperialEntry
	config.Config.Advanced.LinkScenesAfterSceneScraping = r.LinkScenesAfterSceneScraping
	config.Config.Advanced.UseAltSrcInFileMatching = r.UseAltSrcInFileMatching
	config.Config.Advanced.UseAltSrcInScriptFilters = r.UseAltSrcInScriptFilters
	config.Config.Advanced.AutoLimitScraping = r.AutoLimitScraping
	config.Config.Advanced.IgnoreReleasedBefore = parseIgnoreReleasedBefore(ctx, r.IgnoreReleasedBefore)
	if r.PublicURL != nil {
		config.Config.Server.PublicURL = config.NormalizePublicURL(ctx, *r.PublicURL)
	}
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}
func (i ConfigResource) saveOptionsFunscripts(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsFunscripts")
	defer span.End()
	var r RequestSaveOptionsFunscripts
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Funscripts.ScrapeFunscripts = r.ScrapeFunscripts
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) saveOptionsDeoVR(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsDeoVR")
	defer span.End()
	var r RequestSaveOptionsDeoVR
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Interfaces.DeoVR.Enabled = r.Enabled
	config.Config.Interfaces.DeoVR.AuthEnabled = r.AuthEnabled
	config.Config.Interfaces.DeoVR.RenderHeatmaps = r.RenderHeatmaps
	config.Config.Interfaces.DeoVR.RemoteEnabled = r.RemoteEnabled
	config.Config.Interfaces.DeoVR.TrackWatchTime = r.TrackWatchTime
	config.Config.Interfaces.DeoVR.Username = r.Username
	config.Config.Interfaces.Heresphere.AllowFileDeletes = r.AllowFileDeletes
	config.Config.Interfaces.Heresphere.AllowRatingUpdates = r.AllowRatingUpdates
	config.Config.Interfaces.Heresphere.AllowFavoriteUpdates = r.AllowFavoriteUpdates
	config.Config.Interfaces.Heresphere.AllowHspData = r.AllowHspData
	config.Config.Interfaces.Heresphere.AllowTagUpdates = r.AllowTagUpdates
	config.Config.Interfaces.Heresphere.AllowCuepointUpdates = r.AllowCuepointUpdates
	config.Config.Interfaces.Heresphere.AllowWatchlistUpdates = r.AllowWatchlistUpdates
	config.Config.Interfaces.Heresphere.MultitrackCuepoints = r.MultitrackCuepoints
	config.Config.Interfaces.Players.VideoSortSeq = r.VideoSortSeq
	config.Config.Interfaces.Players.ScriptSortSeq = r.ScriptSortSeq
	config.Config.Interfaces.Players.SubtitleSortSeq = r.SubtitleSortSeq
	config.Config.Interfaces.Heresphere.MultitrackCastCuepoints = r.MultitrackCastCuepoints
	config.Config.Interfaces.Heresphere.RetainNonHSPCuepoints = r.RetainNonHSPCuepoints
	if r.Password != config.Config.Interfaces.DeoVR.Password && r.Password != "" && r.Password != config.RedactedSecret {
		hash, _ := bcrypt.GenerateFromPassword([]byte(r.Password), bcrypt.DefaultCost)
		config.Config.Interfaces.DeoVR.Password = string(hash)
	}
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) listStorage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.listStorage")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var vol []models.Volume
	db.Raw(`select id, path, last_scan,is_available, is_enabled, type,
       	(select count(*) from files where files.volume_id = volumes.id) as file_count,
		(select count(*) from files where files.volume_id = volumes.id and files.scene_id = 0) as unmatched_count,
       	(select sum(files.size) from files where files.volume_id = volumes.id) as total_size
		from volumes order by last_scan desc;`).Scan(&vol)

	var out GetStorageResponse
	out.Volumes = vol
	out.MatchOhash = config.Config.Storage.MatchOhash

	// Fallback to default video extensions if none are set
	if len(config.Config.Storage.VideoExt) == 0 {
		out.VideoExt = config.DefaultVideoExtensions
	} else {
		out.VideoExt = config.Config.Storage.VideoExt
	}
	out.ForbiddenVideoExt = config.ForbiddenVideoExtensions
	out.DefaultVideoExt = config.DefaultVideoExtensions
	out.Webhooks = config.Config.Webhooks
	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

func (i ConfigResource) addStorage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.addStorage")
	defer span.End()
	tlog := slog.With("task", "rescan")

	var r NewVolumeRequest
	err := req.ReadEntity(&r)
	if err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	db, _ := models.GetDB(ctx)

	switch r.Type {
	case "local":
		if fi, err := os.Stat(r.Path); os.IsNotExist(err) || !fi.IsDir() {
			tlog.ErrorContext(ctx, "Path does not exist or is not a directory")
			APIError(ctx, req, resp, 400, errors.New("Path does not exist or is not a directory"))
			return
		}

		path, _ := filepath.Abs(r.Path)

		var vol []models.Volume
		vol, _ = gorm.G[models.Volume](db).Where("path = ?", path).Find(ctx)

		if len(vol) > 0 {
			tlog.ErrorContext(ctx, "Folder already exists")
			APIError(ctx, req, resp, 400, errors.New("Folder already exists"))
			return
		}

		nv := models.Volume{Path: path, IsEnabled: true, IsAvailable: true, Type: r.Type}
		nv.Save(ctx)

		tlog.InfoContext(ctx, "Added new storage folder", "path", path)

	case "putio":
		tokenSource := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: r.Token})
		oauthClient := oauth2.NewClient(ctx, tokenSource)
		client := putio.NewClient(oauthClient)

		acct, err := client.Account.Info(ctx)
		if err != nil {
			tlog.ErrorContext(ctx, "Can't verify token")
			APIError(ctx, req, resp, 400, errors.New("Can't verify token"))
			return
		}

		var vol []models.Volume
		vol, _ = gorm.G[models.Volume](db).Where("metadata = ?", r.Token).Find(ctx)

		if len(vol) > 0 {
			tlog.ErrorContext(ctx, "Cloud storage already exists")
			APIError(ctx, req, resp, 400, errors.New("Cloud storage already exists"))
			return
		}

		nv := models.Volume{Path: "Put.io (" + acct.Username + ")", IsEnabled: true, IsAvailable: true, Metadata: r.Token, Type: r.Type}
		nv.Save(ctx)

		tlog.InfoContext(ctx, "Added new cloud storage", "path", nv.Path)
	}

	resp.WriteHeader(http.StatusOK)
}

func (i ConfigResource) removeStorage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.removeStorage")
	defer span.End()
	id, err := strconv.Atoi(req.PathParameter("storage-id"))
	if err != nil {
		resp.WriteHeader(http.StatusBadRequest)
		return
	}

	db, _ := models.GetDB(ctx)

	vol := models.Volume{}
	vol, err = gorm.G[models.Volume](db).Where("id = ?", id).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		resp.WriteHeader(http.StatusNotFound)
		return
	}

	var volumeCount int64
	volumeCount, _ = gorm.G[models.Volume](db).Count(ctx, "*")
	if volumeCount <= 1 {
		APIError(ctx, req, resp, http.StatusBadRequest, errors.New("Cannot remove the last remaining storage location"))
		return
	}

	gorm.G[models.File](db).Where("volume_id = ?", id).Delete(ctx)
	gorm.G[models.Volume](db).Where("id = ?", vol.ID).Delete(ctx)

	tasks.RescanVolumes(ctx, -1)
	tasks.RefreshSceneStatuses(ctx)

	slog.InfoContext(ctx, "Removed storage", "task", "rescan", "path", vol.Path)

	resp.WriteHeader(http.StatusOK)
}

func (i ConfigResource) forceSiteUpdate(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.forceSiteUpdate")
	defer span.End()
	var r struct {
		ScraperId string `json:"scraper_id"`
	}

	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	db, _ := models.GetDB(ctx)

	db.Model(&models.Scene{}).Where("scraper_id = ?", r.ScraperId).Update("needs_update", true)

	// Disable limit scraping when forcing update to allow full re-scrape
	if site, err := gorm.G[models.Site](db).Where("id = ?", r.ScraperId).First(ctx); err == nil {
		if site.LimitScraping {
			site.LimitScraping = false
			site.Save(ctx)
		}
	}
}

func (i ConfigResource) deleteScenes(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.deleteScenes")
	defer span.End()
	var r struct {
		ScraperId string `json:"scraper_id"`
	}

	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	db, _ := models.GetDB(ctx)

	var scenes []models.Scene
	scenes, _ = gorm.G[models.Scene](db).Where("scraper_id = ?", r.ScraperId).Find(ctx)

	for _, obj := range scenes {
		files, _ := obj.GetFiles(ctx)
		for _, file := range files {
			file.SceneID = 0
			file.Save(ctx)
		}
	}

	gorm.G[models.Scene](db).Where("scraper_id = ?", r.ScraperId).Delete(ctx)

	// Disable limit scraping when deleting scenes to allow full re-scrape
	var site models.Site
	if err := db.Where(&models.Site{ID: r.ScraperId}).First(&site).Error; err == nil {
		site.LimitScraping = false
		site.Save(ctx)
	}
}

func (i ConfigResource) getState(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getState")
	defer span.End()
	var out GetStateResponse

	// Only update DLNA state if not migrating to avoid constant DB writes
	if !config.State.Migration.IsRunning {
		tasks.UpdateState(ctx)
	}

	out.Config = config.Config
	config.RedactSecrets(ctx, &out.Config)
	out.CurrentState = config.State
	out.Scrapers = models.GetScrapers(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

// ActivityResponse is the polled scrape/rescan activity state that replaced
// the websocket "service.log" push.
type ActivityResponse struct {
	RunningScrapers   []string `json:"running_scrapers"`
	LastScrapeMessage string   `json:"last_scrape_message"`
	LastRescanMessage string   `json:"last_rescan_message"`
	LockScrape        bool     `json:"lock_scrape"`
	LockRescan        bool     `json:"lock_rescan"`
}

func (i ConfigResource) getActivity(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getActivity")
	defer span.End()
	running, lastScrape, lastRescan := common.SnapshotActivity()
	resp.WriteHeaderAndEntity(http.StatusOK, ActivityResponse{
		RunningScrapers:   running,
		LastScrapeMessage: lastScrape,
		LastRescanMessage: lastRescan,
		LockScrape:        models.CheckLock(ctx, "scrape"),
		LockRescan:        models.CheckLock(ctx, "rescan"),
	})
}

func (i ConfigResource) getSearchState(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getSearchState")
	defer span.End()
	var out GetSearchStateResponse

	out.InProgress = models.CheckLock(ctx, "index")
	out.DocumentCount = 0
	if !out.InProgress { // don't open if in progress, bleve open will hang
		idx, err := tasks.GetSharedIndex(ctx, "scenes")
		if err == nil {
			out.DocumentCount, _ = idx.Bleve.DocCount()
		}
	}

	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

func (i ConfigResource) resetCache(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.resetCache")
	defer span.End()
	cache := req.PathParameter("cache")

	if cache == "images" {
		os.RemoveAll(common.ImgDir)
		os.MkdirAll(common.ImgDir, os.ModePerm)
		config.State.CacheSize.Images = 0
	}

	if cache == "searchIndex" {
		// close cached handles and delete the index atomically (no concurrent
		// search can cache a handle whose files are being removed)
		if err := tasks.ResetSharedIndexes(ctx); err != nil {
			slog.ErrorContext(ctx, "Failed to reset shared indexes", "error", err)
		}
		config.State.CacheSize.SearchIndex = 0
	}

	if cache == "previews" {
		db, _ := models.GetDB(ctx)
		db.Model(&models.Scene{}).Where("has_video_preview = ?", true).Update("has_video_preview", false)

		os.RemoveAll(common.VideoPreviewDir)
		os.MkdirAll(common.VideoPreviewDir, os.ModePerm)
		config.State.CacheSize.Previews = 0
	}

	config.SaveState(ctx)

	resp.WriteHeader(http.StatusOK)
}

func (i ConfigResource) saveOptionsDLNA(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsDLNA")
	defer span.End()
	var r RequestSaveOptionsDLNA
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Interfaces.DLNA.Enabled = r.Enabled
	config.Config.Interfaces.DLNA.ServiceName = r.ServiceName
	config.Config.Interfaces.DLNA.ServiceImage = r.ServiceImage
	config.Config.Interfaces.DLNA.AllowedIP = r.AllowedIP
	config.SaveConfig(ctx)

	if tasks.IsDMSStarted(ctx) {
		tasks.StopDMS(ctx)
		time.Sleep(1 * time.Second)
	}

	if r.Enabled {
		tasks.StartDMS(ctx)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) saveOptionsPreviews(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsPreviews")
	defer span.End()
	var r RequestSaveOptionsPreviews
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Library.Preview.Resolution = r.Resolution
	config.Config.Library.Preview.SnippetAmount = r.SnippetAmount
	config.Config.Library.Preview.StartTime = r.StartTime
	config.Config.Library.Preview.SnippetLength = r.SnippetLength
	config.Config.Library.Preview.ExtraSnippet = r.ExtraSnippet
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) generateTestPreview(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.generateTestPreview")
	defer span.End()
	var r RequestSaveOptionsPreviews
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	// Get first available scene for test preview
	var scene models.Scene
	db, _ := models.GetDB(ctx)
	scene, _ = gorm.G[models.Scene](db).Where("is_available = ?", true).Order("release_date desc").First(ctx)

	files, err := scene.GetFiles(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get scene files", "error", err)
		return
	}
	if len(files) == 0 {
		slog.ErrorContext(ctx, "Scene has no files, cannot generate test preview", "scene", scene.SceneID)
		resp.WriteErrorString(http.StatusBadRequest, "scene has no files")
		return
	}

	// Generate hash for given parameters
	hash := sha1.New()
	hash.Write([]byte(fmt.Sprintf("test-%v-%v-%v-%v-%v-%v", scene.SceneID, r.StartTime, r.SnippetLength, r.SnippetAmount, r.Resolution, r.ExtraSnippet)))

	previewFn := fmt.Sprintf("test%x", hash.Sum(nil))
	destFile := filepath.Join(common.VideoPreviewDir, previewFn+".mp4")

	if r.Regenerate {
		// Force regeneration of the test preview for the selected video
		os.Remove(destFile)
	}

	if _, err := os.Stat(destFile); os.IsNotExist(err) {
		// Preview file does not exist, generate it. Run detached from the
		// request context so the render survives the handler returning.
		go func() {
			ctx := context.Background() // TODO: Get from ctx
			tasks.RenderPreview(
				ctx,
				files[0].GetPath(ctx),
				destFile,
				files[0].VideoProjection,
				r.StartTime,
				r.SnippetLength,
				r.SnippetAmount,
				r.Resolution,
				r.ExtraSnippet,
			)
		}()

		resp.WriteHeaderAndEntity(http.StatusOK, map[string]string{"previewFn": previewFn})
		return
	}

	resp.WriteHeaderAndEntity(http.StatusOK, map[string]string{"previewFn": previewFn})
}

func (i ConfigResource) getFunscriptsCount(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getFunscriptsCount")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var r GetFunscriptCountResponse

	// two flat queries instead of preloading every scripted scene with files
	db.Model(&models.Scene{}).Where("is_scripted = ?", true).Count(&r.Total)

	var sceneIDs []uint
	db.Model(&models.Scene{}).Where("is_scripted = ?", true).Pluck("id", &sceneIDs)
	if len(sceneIDs) > 0 {
		var files []models.File
		// ordered so the first file per scene is the preferred script
		db.Where("scene_id in (?) and type = ?", sceneIDs, "script").
			Order("scene_id, is_selected_script DESC, created_time DESC").Find(&files)

		seen := map[uint]bool{}
		for _, f := range files {
			if seen[f.SceneID] {
				continue
			}
			seen[f.SceneID] = true
			if !f.IsExported {
				r.Updated++
			}
		}
	}

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) saveOptionsTaskSchedule(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsTaskSchedule")
	defer span.End()
	var r RequestSaveOptionsTaskSchedule
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	if r.RescrapeHourEnd > 23 {
		r.RescrapeHourEnd -= 24
	}
	if r.RescanHourEnd > 23 {
		r.RescanHourEnd -= 24
	}
	if r.PreviewHourEnd > 23 {
		r.PreviewHourEnd -= 24
	}

	config.Config.Cron.RescrapeSchedule.Enabled = r.RescrapeEnabled
	config.Config.Cron.RescrapeSchedule.HourInterval = r.RescrapeHourInterval
	config.Config.Cron.RescrapeSchedule.UseRange = r.RescrapeUseRange
	config.Config.Cron.RescrapeSchedule.MinuteStart = r.RescrapeMinuteStart
	config.Config.Cron.RescrapeSchedule.HourStart = r.RescrapeHourStart
	config.Config.Cron.RescrapeSchedule.HourEnd = r.RescrapeHourEnd
	config.Config.Cron.RescrapeSchedule.RunAtStartDelay = r.RescrapeStartDelay

	config.Config.Cron.RescanSchedule.Enabled = r.RescanEnabled
	config.Config.Cron.RescanSchedule.HourInterval = r.RescanHourInterval
	config.Config.Cron.RescanSchedule.UseRange = r.RescanUseRange
	config.Config.Cron.RescanSchedule.MinuteStart = r.RescanMinuteStart
	config.Config.Cron.RescanSchedule.HourStart = r.RescanHourStart
	config.Config.Cron.RescanSchedule.HourEnd = r.RescanHourEnd
	config.Config.Cron.RescanSchedule.RunAtStartDelay = r.RescanStartDelay

	config.Config.Cron.PreviewSchedule.Enabled = r.PreviewEnabled
	config.Config.Cron.PreviewSchedule.HourInterval = r.PreviewHourInterval
	config.Config.Cron.PreviewSchedule.UseRange = r.PreviewUseRange
	config.Config.Cron.PreviewSchedule.MinuteStart = r.PreviewMinuteStart
	config.Config.Cron.PreviewSchedule.HourStart = r.PreviewHourStart
	config.Config.Cron.PreviewSchedule.HourEnd = r.PreviewHourEnd
	config.Config.Cron.PreviewSchedule.RunAtStartDelay = r.PreviewStartDelay

	config.Config.Cron.ActorRescrapeSchedule.Enabled = r.ActorRescrapeEnabled
	config.Config.Cron.ActorRescrapeSchedule.HourInterval = r.ActorRescrapeHourInterval
	config.Config.Cron.ActorRescrapeSchedule.UseRange = r.ActorRescrapeUseRange
	config.Config.Cron.ActorRescrapeSchedule.MinuteStart = r.ActorRescrapeMinuteStart
	config.Config.Cron.ActorRescrapeSchedule.HourStart = r.ActorRescrapeHourStart
	config.Config.Cron.ActorRescrapeSchedule.HourEnd = r.ActorRescrapeHourEnd
	config.Config.Cron.ActorRescrapeSchedule.RunAtStartDelay = r.ActorRescrapeStartDelay

	config.Config.Cron.StashdbRescrapeSchedule.Enabled = r.StashdbRescrapeEnabled
	config.Config.Cron.StashdbRescrapeSchedule.HourInterval = r.StashdbRescrapeHourInterval
	config.Config.Cron.StashdbRescrapeSchedule.UseRange = r.StashdbRescrapeUseRange
	config.Config.Cron.StashdbRescrapeSchedule.MinuteStart = r.StashdbRescrapeMinuteStart
	config.Config.Cron.StashdbRescrapeSchedule.HourStart = r.StashdbRescrapeHourStart
	config.Config.Cron.StashdbRescrapeSchedule.HourEnd = r.StashdbRescrapeHourEnd
	config.Config.Cron.StashdbRescrapeSchedule.RunAtStartDelay = r.StashdbRescrapeStartDelay

	config.Config.Cron.LinkScenesSchedule.Enabled = r.LinkScenesEnabled
	config.Config.Cron.LinkScenesSchedule.HourInterval = r.LinkScenesHourInterval
	config.Config.Cron.LinkScenesSchedule.UseRange = r.LinkScenesUseRange
	config.Config.Cron.LinkScenesSchedule.MinuteStart = r.LinkScenesMinuteStart
	config.Config.Cron.LinkScenesSchedule.HourStart = r.LinkScenesHourStart
	config.Config.Cron.LinkScenesSchedule.HourEnd = r.LinkScenesHourEnd
	config.Config.Cron.LinkScenesSchedule.RunAtStartDelay = r.LinkScenesStartDelay

	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

func (i ConfigResource) getDefaultCuepoints(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getDefaultCuepoints")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var kv models.KV
	kv.Key = "cuepoints"
	kvGot, _ := gorm.G[models.KV](db).Where("`key` = ?", kv.Key).First(ctx)
	kv = kvGot

	var cp RequestCuepointsResponse
	json.Unmarshal([]byte(kv.Value), &cp)
	resp.WriteHeaderAndEntity(http.StatusOK, &cp)
}

func (i ConfigResource) createCustomSite(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.createCustomSite")
	defer span.End()
	var r RequestSCustomSiteCreate
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}
	if r.Url == "" || r.Name == "" {
		return
	}
	r.Url = strings.TrimSpace(r.Url)
	r.Name = strings.TrimSpace(r.Name)
	r.Company = strings.TrimSpace(r.Company)
	r.Avatar = strings.TrimSpace(r.Avatar)
	r.MasterSiteId = strings.TrimSpace(r.MasterSiteId)
	if r.Company == "" {
		r.Company = r.Name
	}

	var scraperConfig config.ScraperList
	scraperConfig.Load(ctx)

	re := regexp.MustCompile(`^(https?://)?(www\.)?([^./]+)\.`)
	match := re.FindStringSubmatch(r.Url)
	if len(match) < 3 {
		return
	}

	r.Url = strings.TrimSuffix(r.Url, "/")

	scrapers := make(map[string][]config.ScraperConfig)
	scrapers["povr"] = scraperConfig.CustomScrapers.PovrScrapers
	scrapers["slr"] = scraperConfig.CustomScrapers.SlrScrapers
	scrapers["stashdb"] = scraperConfig.CustomScrapers.StashDbScrapers
	scrapers["vrphub"] = scraperConfig.CustomScrapers.VrphubScrapers
	scrapers["vrporn"] = scraperConfig.CustomScrapers.VrpornScrapers
	scrapers["realvr"] = scraperConfig.CustomScrapers.RealVRScrapers

	exists := false
	for key, group := range scrapers {
		for idx, site := range group {
			if site.URL == r.Url {
				exists = true
				scrapers[key][idx].Name = r.Name
				scrapers[key][idx].Company = r.Company
				scrapers[key][idx].AvatarUrl = r.Avatar
				scrapers[key][idx].MasterSiteId = r.MasterSiteId
			}
		}
	}

	if !exists {
		scraper := config.ScraperConfig{URL: r.Url, Name: r.Name, Company: r.Company, AvatarUrl: r.Avatar, MasterSiteId: r.MasterSiteId}
		switch match[3] {
		case "povr":
			scrapers["povr"] = append(scrapers["povr"], scraper)
		case "sexlikereal":
			scrapers["slr"] = append(scrapers["slr"], scraper)
		case "stashdb":
			scrapers["stashdb"] = append(scrapers["stashdb"], scraper)
		case "vrphub":
			scrapers["vrphub"] = append(scrapers["vrphub"], scraper)
		case "vrporn":
			scrapers["vrporn"] = append(scrapers["vrporn"], scraper)
		case "realvr":
			scrapers["realvr"] = append(scrapers["realvr"], scraper)
		}
	}
	scraperConfig.CustomScrapers.PovrScrapers = scrapers["povr"]
	scraperConfig.CustomScrapers.SlrScrapers = scrapers["slr"]
	scraperConfig.CustomScrapers.StashDbScrapers = scrapers["stashdb"]
	scraperConfig.CustomScrapers.VrphubScrapers = scrapers["vrphub"]
	scraperConfig.CustomScrapers.VrpornScrapers = scrapers["vrporn"]
	scraperConfig.CustomScrapers.RealVRScrapers = scrapers["realvr"]
	fName := filepath.Join(common.AppDir, "scrapers.json")
	list, _ := json.MarshalIndent(scraperConfig, "", "  ")
	os.WriteFile(fName, list, 0644)

	resp.WriteHeader(http.StatusOK)
}
func (i ConfigResource) saveOptionsStorage(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveOptionsStorage")
	defer span.End()
	var r RequestSaveOptionsStorage
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	config.Config.Storage.MatchOhash = r.MatchOhash

	// Filter, normalize, and deduplicate extensions
	var allowedExt []string
	extSet := make(map[string]struct{})
	for _, ext := range r.VideoExt {
		cleanExt := strings.TrimSpace(strings.ToLower(ext))
		if cleanExt == "" || cleanExt == "." || strings.Contains(cleanExt, " ") {
			continue
		}
		if !strings.HasPrefix(cleanExt, ".") {
			cleanExt = "." + cleanExt
		}
		// Only allow extensions that are a dot followed by alphanumeric characters
		matched, _ := regexp.MatchString(`^\.[a-z0-9]+$`, cleanExt)
		if !matched {
			continue
		}
		forbidden := false
		for _, f := range config.ForbiddenVideoExtensions {
			if cleanExt == f {
				forbidden = true
				break
			}
		}
		if forbidden {
			continue
		}
		if _, exists := extSet[cleanExt]; !exists {
			extSet[cleanExt] = struct{}{}
			allowedExt = append(allowedExt, cleanExt)
		}
	}
	if len(allowedExt) == 0 {
		allowedExt = config.DefaultVideoExtensions
	}
	config.Config.Storage.VideoExt = allowedExt

	config.Config.Webhooks.TriggerExternalImport = normalizeWebhook(ctx, r.Webhooks.TriggerExternalImport)
	config.Config.Webhooks.RefreshExternalImport = normalizeWebhook(ctx, r.Webhooks.RefreshExternalImport)
	config.SaveConfig(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, r)
}

// normalizeWebhook trims the URL and restricts the method to GET/POST/PUT,
// falling back to GET for anything else.
func normalizeWebhook(ctx context.Context, w config.WebhookConfig) config.WebhookConfig {
	ctx, span := XBVRTrace.Start(ctx, "api.normalizeWebhook")
	defer span.End()
	w.URL = strings.TrimSpace(w.URL)
	switch strings.ToUpper(strings.TrimSpace(w.Method)) {
	case "GET", "POST", "PUT":
		w.Method = strings.ToUpper(strings.TrimSpace(w.Method))
	default:
		w.Method = "GET"
	}
	return w
}

func (i ConfigResource) getCollectorConfigs(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.getCollectorConfigs")
	defer span.End()
	list := scrape.GetAllScrapeHttpConfigs(ctx)
	resp.WriteHeaderAndEntity(http.StatusOK, &list)
}

func (i ConfigResource) saveCollectorConfigs(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.saveCollectorConfigs")
	defer span.End()
	var r RequestSaveCollectorConfig

	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	if r.DomainKey == "" {
		APIError(ctx, req, resp, http.StatusInternalServerError, nil)
		slog.ErrorContext(ctx, "Could not save collector config - name for config not found")
		return
	}
	var config scrape.ScrapeHttpConfig
	config.Cookies = r.Cookies
	config.Headers = r.Headers
	config.Body = r.Body
	config.Other = r.Other
	scrape.SaveScrapeHttpConfig(ctx, r.DomainKey, config)
}
func (i ConfigResource) deleteCollectorConfig(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.ConfigResource.deleteCollectorConfig")
	defer span.End()
	var r RequestSaveCollectorConfig

	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	if r.DomainKey == "" {
		APIError(ctx, req, resp, http.StatusInternalServerError, nil)
		slog.ErrorContext(ctx, "Could not delete collector config - name for config not found")
		return
	}
	var kv models.KV
	kv.Key = r.DomainKey
	kv.Delete(ctx)
}
