package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-resty/resty/v2"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/tasks"
)

type RequestScrapeJAVR struct {
	Scraper string `json:"s"`
	Query   string `json:"q"`
}

type RequestScrapeTPDB struct {
	ApiToken string `json:"apiToken"`
	SceneUrl string `json:"sceneUrl"`
}

type RequestSingleScrape struct {
	Site           string                            `json:"site"`
	SceneUrl       string                            `json:"sceneurl"`
	AdditionalInfo []RequestSingleScrapeAdditionInfo `json:"additionalinfo"`
}

type RequestSingleScrapeAdditionInfo struct {
	FieldName   string `json:"fieldName"`
	FieldPrompt string `json:"fieldPrompt"`
	Placeholder string `json:"placeholder"`
	FieldValue  string `json:"fieldValue"`
	Required    bool   `json:"required"`
	Type        string `json:"type"`
}
type ResponseBackupBundle struct {
	Response string `json:"status"`
}

type ResponseSceneScrape struct {
	Response string       `json:"status"`
	Scene    models.Scene `json:"scene"`
}

type TaskResource struct{}

func (i TaskResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.GET("/rescan", i.rescan)
	r.GET("/rescan/:storage-id", i.rescan)
	r.GET("/scene-refresh", i.sceneRrefresh)
	r.GET("/clean-tags", i.cleanTags)
	r.GET("/scrape", i.scrape)
	r.POST("/singlescrape", i.singleScrape)
	r.GET("/index", i.index)
	r.GET("/preview/generate", i.previewGenerate)
	r.GET("/preview/stop", i.previewStop)
	r.GET("/preview/status", i.previewStatus)
	r.GET("/transcode/run", i.transcodeRun)
	r.GET("/transcode/stop", i.transcodeStop)
	r.GET("/transcode/status", i.transcodeStatus)
	r.GET("/transcode/queue", i.transcodeQueueItems)
	r.GET("/transcode/workers", i.transcodeWorkers)
	r.GET("/transcode/scene/:scene-id", i.transcodeScene)
	r.GET("/funscript/export-all", i.exportAllFunscripts)
	r.GET("/funscript/export-new", i.exportNewFunscripts)
	r.GET("/bundle/backup", i.backupBundle)
	r.POST("/bundle/restore", i.restoreBundle)
	r.POST("/scrape-javr", i.scrapeJAVR)
	r.POST("/scrape-tpdb", i.scrapeTPDB)
	r.GET("/relink_alt_aource_scenes", i.relink_alt_aource_scenes)
	r.GET("/webhook/:webhook-name", i.triggerWebhook)
}

func (i TaskResource) rescan(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.rescan")
	defer span.End()
	id, err := strconv.Atoi(c.Param("storage-id"))
	if err != nil {
		// no storage-id, refresh all
		go func() {
			ctx, span := DetachedSpan(ctx, "api.TaskResource.rescan.worker")
			defer span.End()
			tasks.RescanVolumes(ctx, -1)
		}()
		return
	} else {
		// just refresh the specified path
		go func() {
			ctx, span := DetachedSpan(ctx, "api.TaskResource.rescan.worker")
			defer span.End()
			tasks.RescanVolumes(ctx, id)
		}()
	}
}

func (i TaskResource) sceneRrefresh(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.sceneRrefresh")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.sceneRrefresh.worker")
		defer span.End()
		tasks.RefreshSceneStatuses(ctx) // detached background job; see trace attribution policy
	}()
}

// triggerWebhook executes one of the configured webhooks (Options -> Storage
// -> Webhooks) server-side, so the browser is not subject to CORS and
// configured headers are not exposed at trigger time.
func (i TaskResource) triggerWebhook(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.triggerWebhook")
	defer span.End()

	var webhook config.WebhookConfig
	switch c.Param("webhook-name") {
	case "trigger-import":
		webhook = config.Config.Webhooks.TriggerExternalImport
	case "refresh-import":
		webhook = config.Config.Webhooks.RefreshExternalImport
	default:
		APIError(c, http.StatusBadRequest, errors.New("unknown webhook"))
		return
	}

	if webhook.URL == "" {
		APIError(c, http.StatusBadRequest, errors.New("webhook URL is not configured"))
		return
	}

	// Parse headers: one `Key: Value` per line, blank and malformed lines skipped
	headers := map[string]string{}
	for _, line := range strings.Split(webhook.Headers, "\n") {
		key, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if !found || strings.TrimSpace(key) == "" {
			continue
		}
		headers[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}

	r := resty.New().SetTimeout(60 * time.Second).R().SetHeaders(headers)

	var whResp *resty.Response
	var err error
	switch webhook.Method {
	case "POST":
		whResp, err = r.Post(webhook.URL)
	case "PUT":
		whResp, err = r.Put(webhook.URL)
	default:
		whResp, err = r.Get(webhook.URL)
	}
	if err != nil {
		slog.ErrorContext(ctx, "Webhook request failed", "error", err)
		APIError(c, http.StatusBadGateway, err)
		return
	}
	if whResp.IsError() {
		slog.ErrorContext(ctx, "Webhook responded with error status", "status", whResp.StatusCode())
		APIError(c, http.StatusBadGateway, fmt.Errorf("webhook responded with status %d", whResp.StatusCode()))
		return
	}

	slog.InfoContext(ctx, "Webhook triggered", "status", whResp.StatusCode())
	c.Status(http.StatusOK)
}

func (i TaskResource) cleanTags(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.cleanTags")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.cleanTags.worker")
		defer span.End()
		tasks.CleanTags(ctx) // detached background job; see trace attribution policy
	}()
}

func (i TaskResource) index(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.index")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.index.worker")
		defer span.End()
		tasks.SearchIndex(ctx) // detached background job; see trace attribution policy
	}()
}

func (i TaskResource) scrape(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrape")
	defer span.End()
	qSiteID := c.Query("site")
	if qSiteID == "" {
		qSiteID = "_enabled"
	}
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.scrape.worker")
		defer span.End()
		tasks.Scrape(ctx, qSiteID, "", "") // detached background job; see trace attribution policy
	}()
}
func (i TaskResource) singleScrape(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.singleScrape")
	defer span.End()
	var scrapeParams RequestSingleScrape
	if err := c.ShouldBindJSON(&scrapeParams); err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		c.String(http.StatusBadRequest, "invalid request body")
		return
	}
	if err := common.ValidateOutboundURL(ctx, scrapeParams.SceneUrl); err != nil {
		slog.WarnContext(ctx, "Rejected scene URL", "url", scrapeParams.SceneUrl, "error", err)
		c.String(http.StatusBadRequest, "scene URL is not allowed: "+err.Error())
		return
	}
	additionalInfo, _ := json.Marshal(scrapeParams.AdditionalInfo)

	newScene := tasks.ScrapeSingleScene(ctx, scrapeParams.Site, scrapeParams.SceneUrl, string(additionalInfo))

	createResp := &ResponseSceneScrape{
		Response: "OK",
		Scene:    newScene,
	}
	c.JSON(http.StatusOK, createResp)
}

func (i TaskResource) exportAllFunscripts(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.exportAllFunscripts")
	defer span.End()
	tasks.ExportFunscripts(ctx, c.Writer, false)
}

func (i TaskResource) exportNewFunscripts(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.exportNewFunscripts")
	defer span.End()
	tasks.ExportFunscripts(ctx, c.Writer, true)
}

func (i TaskResource) backupBundle(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.backupBundle")
	defer span.End()
	inclAllSites, _ := strconv.ParseBool(c.Query("allSites"))
	onlyIncludeOfficalSites, _ := strconv.ParseBool(c.Query("onlyIncludeOfficalSites"))
	inclScenes, _ := strconv.ParseBool(c.Query("inclScenes"))
	inclFileLinks, _ := strconv.ParseBool(c.Query("inclLinks"))
	inclCuepoints, _ := strconv.ParseBool(c.Query("inclCuepoints"))
	inclHistory, _ := strconv.ParseBool(c.Query("inclHistory"))
	inclPlaylists, _ := strconv.ParseBool(c.Query("inclPlaylists"))
	inclActorAkas, _ := strconv.ParseBool(c.Query("inclActorAkas"))
	inclTagGroups, _ := strconv.ParseBool(c.Query("inclTagGroups"))
	inclVolumes, _ := strconv.ParseBool(c.Query("inclVolumes"))
	inclSites, _ := strconv.ParseBool(c.Query("inclSites"))
	inclActions, _ := strconv.ParseBool(c.Query("inclActions"))
	inclExtRefs, _ := strconv.ParseBool(c.Query("inclExtRefs"))
	inclActors, _ := strconv.ParseBool(c.Query("inclActors"))
	inclActorActions, _ := strconv.ParseBool(c.Query("inclActorActions"))
	inclConfig, _ := strconv.ParseBool(c.Query("inclConfig"))
	extRefSubset := c.Query("extRefSubset")
	playlistId := c.Query("playlistId")
	download := c.Query("download")
	bundlePassword := c.Query("bundlePassword")

	// Credential settings are always encrypted with the bundle password and
	// never scrubbed from the export — so a password is mandatory when
	// config settings are included.
	if inclConfig && bundlePassword == "" {
		APIError(c, http.StatusBadRequest, errors.New("a bundle password is required when including config settings"))
		return
	}

	bundle := tasks.BackupBundle(ctx, inclAllSites, onlyIncludeOfficalSites, inclScenes, inclFileLinks, inclCuepoints, inclHistory, inclPlaylists,
		inclActorAkas, inclTagGroups, inclVolumes, inclSites, inclActions, inclExtRefs, inclActors, inclActorActions, inclConfig, extRefSubset, playlistId, "", "", bundlePassword)
	if download == "true" {
		c.JSON(http.StatusOK, ResponseBackupBundle{Response: "Ready to Download from http://xxx.xxx.xxx.xxx:9999/download/xbvr-content-bundle.json"})
	} else {
		// not downloading, display the bundle data
		c.JSON(http.StatusOK, (bundle))
	}

}

func (i TaskResource) restoreBundle(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.restoreBundle")
	defer span.End()
	var r tasks.RequestRestore

	if err := c.ShouldBindJSON(&r); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}

	// Reject malformed bundles synchronously so a decode failure surfaces as
	// an HTTP 400 instead of a silent partial import (#2247). The bundleUrl
	// path can't be validated here — the data is only downloaded inside the
	// async task, which aborts before any database writes on a decode error.
	if r.UploadData != "" {
		if err := tasks.ValidateBundle(ctx, r.UploadData); err != nil {
			APIError(c, http.StatusBadRequest, err)
			return
		}
	}

	// Detach from the request context: the restore keeps running after the
	// handler returns, and a request-scoped ctx would cancel it immediately.
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.restoreBundle.worker")
		defer span.End()
		tasks.RestoreBundle(ctx, r)
	}()
}

func (i TaskResource) previewGenerate(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewGenerate")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.previewGenerate.worker")
		defer span.End()
		tasks.GeneratePreviews(ctx) // detached background job; see trace attribution policy
	}()
}

func (i TaskResource) previewStop(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewStop")
	defer span.End()
	tasks.StopPreviewGeneration(ctx)
	c.Status(http.StatusOK)
}

func (i TaskResource) previewStatus(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewStatus")
	defer span.End()
	c.JSON(http.StatusOK, tasks.GetPreviewQueueStatus(ctx))
}

func (i TaskResource) transcodeRun(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeRun")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.transcodeRun.worker")
		defer span.End()
		tasks.GenerateTranscodes(ctx, nil)
	}()
}

func (i TaskResource) transcodeStop(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeStop")
	defer span.End()
	tasks.StopTranscodeGeneration(ctx)
	c.Status(http.StatusOK)
}

func (i TaskResource) transcodeStatus(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeStatus")
	defer span.End()
	c.JSON(http.StatusOK, tasks.GetTranscodeQueueStatus(ctx))
}

// transcodeQueueItems returns the queued + in-flight transcode variants for
// the UI's per-variant markers.
func (i TaskResource) transcodeQueueItems(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeQueueItems")
	defer span.End()
	c.JSON(http.StatusOK, tasks.GetTranscodeQueueItems(ctx))
}

func (i TaskResource) transcodeWorkers(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeWorkers")
	defer span.End()
	c.JSON(http.StatusOK, tasks.ListConnectedWorkers(ctx))
}

// transcodeScene queues the transcode of a single scene's best candidate
// (the largest non-transcode red/orange file) for an explicit target device
// supplied via the ?device= query parameter — the manual trigger never
// reads the config default. The path param is the string scene_id (same as
// GET /api/scene/{id}); it is resolved via GetIfExist.
func (i TaskResource) transcodeScene(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.transcodeScene")
	defer span.End()
	device := c.Query("device")
	if device == "" {
		APIError(c, http.StatusBadRequest, errors.New("a target device is required (?device=)"))
		return
	}
	if _, ok := models.TranscodeTargetForDevice(device); !ok {
		APIError(c, http.StatusBadRequest, fmt.Errorf("unknown target device %q", device))
		return
	}
	sceneID := c.Param("scene-id")
	var scene models.Scene
	if err := scene.GetIfExist(ctx, sceneID); err != nil {
		APIError(c, http.StatusNotFound, fmt.Errorf("scene not found: %s", sceneID))
		return
	}
	file, plan, err := tasks.EnqueueSceneTranscode(ctx, scene, device)
	if err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"file_id":         file.ID,
		"filename":        file.Filename,
		"output_filename": plan.OutFilename,
		"device":          plan.Device,
		"label":           plan.Label,
		"width":           plan.Width,
		"height":          plan.Height,
	})
}

func (i TaskResource) scrapeJAVR(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrapeJAVR")
	defer span.End()
	var r RequestScrapeJAVR
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.Query != "" {
		go func() {
			ctx, span := DetachedSpan(ctx, "api.TaskResource.scrapeJAVR.worker")
			defer span.End()
			tasks.ScrapeJAVR(ctx, r.Query, r.Scraper)
		}()
	}
}

func (i TaskResource) scrapeTPDB(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrapeTPDB")
	defer span.End()
	var r RequestScrapeTPDB
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.ApiToken != "" && r.SceneUrl != "" {
		if err := common.ValidateOutboundURL(ctx, r.SceneUrl); err != nil {
			slog.WarnContext(ctx, "Rejected TPDB scene URL", "url", r.SceneUrl, "error", err)
			c.String(http.StatusBadRequest, "scene URL is not allowed: "+err.Error())
			return
		}
		go func() {
			ctx, span := DetachedSpan(ctx, "api.TaskResource.scrapeTPDB.worker")
			defer span.End()
			tasks.ScrapeTPDB(ctx, strings.TrimSpace(r.ApiToken), strings.TrimSpace(r.SceneUrl))
		}()
	}
}
func (i TaskResource) relink_alt_aource_scenes(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.relink_alt_aource_scenes")
	defer span.End()
	go func() {
		ctx, span := DetachedSpan(ctx, "api.TaskResource.relink_alt_aource_scenes.worker")
		defer span.End()
		tasks.MatchAlternateSources(ctx) // detached background job; see trace attribution policy
	}()
}
