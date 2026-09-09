package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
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

func (i TaskResource) WebService() *restful.WebService {
	tags := []string{"Task"}

	ws := new(restful.WebService)

	ws.Path("/api/task").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("/rescan").To(i.rescan).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/rescan/{storage-id}").To(i.rescan).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/scene-refresh").To(i.sceneRrefresh).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/clean-tags").To(i.cleanTags).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/scrape").To(i.scrape).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/singlescrape").To(i.singleScrape).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseSceneScrape{}))

	ws.Route(ws.GET("/index").To(i.index).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/preview/generate").To(i.previewGenerate).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/preview/stop").To(i.previewStop).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/preview/status").To(i.previewStatus).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(tasks.PreviewQueueStatus{}))

	ws.Route(ws.GET("/funscript/export-all").To(i.exportAllFunscripts).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/funscript/export-new").To(i.exportNewFunscripts).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/bundle/backup").To(i.backupBundle).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseBackupBundle{}))

	ws.Route(ws.POST("/bundle/restore").To(i.restoreBundle).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/scrape-javr").To(i.scrapeJAVR).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/scrape-tpdb").To(i.scrapeTPDB).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/relink_alt_aource_scenes").To(i.relink_alt_aource_scenes).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.GET("/webhook/{webhook-name}").To(i.triggerWebhook).
		Param(ws.PathParameter("webhook-name", "Webhook to trigger - possible choices are `trigger-import` and `refresh-import`").DataType("string")).
		Metadata(restfulspec.KeyOpenAPITags, tags))
	return ws
}

func (i TaskResource) rescan(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.rescan")
	defer span.End()
	id, err := strconv.Atoi(req.PathParameter("storage-id"))
	if err != nil {
		// no storage-id, refresh all
		go tasks.RescanVolumes(ctx, -1)
		return
	} else {
		// just refresh the specified path
		go tasks.RescanVolumes(ctx, id)
	}
}

func (i TaskResource) sceneRrefresh(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.sceneRrefresh")
	defer span.End()
	go tasks.RefreshSceneStatuses(context.Background()) // detached background job; see trace attribution policy
}

// triggerWebhook executes one of the configured webhooks (Options -> Storage
// -> Webhooks) server-side, so the browser is not subject to CORS and
// configured headers are not exposed at trigger time.
func (i TaskResource) triggerWebhook(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.triggerWebhook")
	defer span.End()

	var webhook config.WebhookConfig
	switch req.PathParameter("webhook-name") {
	case "trigger-import":
		webhook = config.Config.Webhooks.TriggerExternalImport
	case "refresh-import":
		webhook = config.Config.Webhooks.RefreshExternalImport
	default:
		APIError(ctx, req, resp, http.StatusBadRequest, errors.New("unknown webhook"))
		return
	}

	if webhook.URL == "" {
		APIError(ctx, req, resp, http.StatusBadRequest, errors.New("webhook URL is not configured"))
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
		APIError(ctx, req, resp, http.StatusBadGateway, err)
		return
	}
	if whResp.IsError() {
		slog.ErrorContext(ctx, "Webhook responded with error status", "status", whResp.StatusCode())
		APIError(ctx, req, resp, http.StatusBadGateway, fmt.Errorf("webhook responded with status %d", whResp.StatusCode()))
		return
	}

	slog.InfoContext(ctx, "Webhook triggered", "status", whResp.StatusCode())
	resp.WriteHeader(http.StatusOK)
}

func (i TaskResource) cleanTags(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.cleanTags")
	defer span.End()
	go tasks.CleanTags(context.Background()) // detached background job; see trace attribution policy
}

func (i TaskResource) index(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.index")
	defer span.End()
	go tasks.SearchIndex(context.Background()) // detached background job; see trace attribution policy
}

func (i TaskResource) scrape(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrape")
	defer span.End()
	qSiteID := req.QueryParameter("site")
	if qSiteID == "" {
		qSiteID = "_enabled"
	}
	go tasks.Scrape(context.Background(), qSiteID, "", "") // detached background job; see trace attribution policy
}
func (i TaskResource) singleScrape(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.singleScrape")
	defer span.End()
	var scrapeParams RequestSingleScrape
	if err := req.ReadEntity(&scrapeParams); err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		resp.WriteErrorString(http.StatusBadRequest, "invalid request body")
		return
	}
	if err := common.ValidateOutboundURL(ctx, scrapeParams.SceneUrl); err != nil {
		slog.WarnContext(ctx, "Rejected scene URL", "url", scrapeParams.SceneUrl, "error", err)
		resp.WriteErrorString(http.StatusBadRequest, "scene URL is not allowed: "+err.Error())
		return
	}
	additionalInfo, _ := json.Marshal(scrapeParams.AdditionalInfo)

	newScene := tasks.ScrapeSingleScene(ctx, scrapeParams.Site, scrapeParams.SceneUrl, string(additionalInfo))

	createResp := &ResponseSceneScrape{
		Response: "OK",
		Scene:    newScene,
	}
	resp.WriteHeaderAndEntity(http.StatusOK, createResp)
}

func (i TaskResource) exportAllFunscripts(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.exportAllFunscripts")
	defer span.End()
	tasks.ExportFunscripts(ctx, resp.ResponseWriter, false)
}

func (i TaskResource) exportNewFunscripts(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.exportNewFunscripts")
	defer span.End()
	tasks.ExportFunscripts(ctx, resp.ResponseWriter, true)
}

func (i TaskResource) backupBundle(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.backupBundle")
	defer span.End()
	inclAllSites, _ := strconv.ParseBool(req.QueryParameter("allSites"))
	onlyIncludeOfficalSites, _ := strconv.ParseBool(req.QueryParameter("onlyIncludeOfficalSites"))
	inclScenes, _ := strconv.ParseBool(req.QueryParameter("inclScenes"))
	inclFileLinks, _ := strconv.ParseBool(req.QueryParameter("inclLinks"))
	inclCuepoints, _ := strconv.ParseBool(req.QueryParameter("inclCuepoints"))
	inclHistory, _ := strconv.ParseBool(req.QueryParameter("inclHistory"))
	inclPlaylists, _ := strconv.ParseBool(req.QueryParameter("inclPlaylists"))
	inclActorAkas, _ := strconv.ParseBool(req.QueryParameter("inclActorAkas"))
	inclTagGroups, _ := strconv.ParseBool(req.QueryParameter("inclTagGroups"))
	inclVolumes, _ := strconv.ParseBool(req.QueryParameter("inclVolumes"))
	inclSites, _ := strconv.ParseBool(req.QueryParameter("inclSites"))
	inclActions, _ := strconv.ParseBool(req.QueryParameter("inclActions"))
	inclExtRefs, _ := strconv.ParseBool(req.QueryParameter("inclExtRefs"))
	inclActors, _ := strconv.ParseBool(req.QueryParameter("inclActors"))
	inclActorActions, _ := strconv.ParseBool(req.QueryParameter("inclActorActions"))
	inclConfig, _ := strconv.ParseBool(req.QueryParameter("inclConfig"))
	extRefSubset := req.QueryParameter("extRefSubset")
	playlistId := req.QueryParameter("playlistId")
	download := req.QueryParameter("download")
	bundlePassword := req.QueryParameter("bundlePassword")

	// Credential settings are always encrypted with the bundle password and
	// never scrubbed from the export — so a password is mandatory when
	// config settings are included.
	if inclConfig && bundlePassword == "" {
		APIError(ctx, req, resp, http.StatusBadRequest, errors.New("a bundle password is required when including config settings"))
		return
	}

	bundle := tasks.BackupBundle(ctx, inclAllSites, onlyIncludeOfficalSites, inclScenes, inclFileLinks, inclCuepoints, inclHistory, inclPlaylists,
		inclActorAkas, inclTagGroups, inclVolumes, inclSites, inclActions, inclExtRefs, inclActors, inclActorActions, inclConfig, extRefSubset, playlistId, "", "", bundlePassword)
	if download == "true" {
		resp.WriteHeaderAndEntity(http.StatusOK, ResponseBackupBundle{Response: "Ready to Download from http://xxx.xxx.xxx.xxx:9999/download/xbvr-content-bundle.json"})
	} else {
		// not downloading, display the bundle data
		resp.WriteHeaderAndEntity(http.StatusOK, (bundle))
	}

}

func (i TaskResource) restoreBundle(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.restoreBundle")
	defer span.End()
	var r tasks.RequestRestore

	if err := req.ReadEntity(&r); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	// Reject malformed bundles synchronously so a decode failure surfaces as
	// an HTTP 400 instead of a silent partial import (#2247). The bundleUrl
	// path can't be validated here — the data is only downloaded inside the
	// async task, which aborts before any database writes on a decode error.
	if r.UploadData != "" {
		if err := tasks.ValidateBundle(ctx, r.UploadData); err != nil {
			APIError(ctx, req, resp, http.StatusBadRequest, err)
			return
		}
	}

	// Detach from the request context: the restore keeps running after the
	// handler returns, and a request-scoped ctx would cancel it immediately.
	go tasks.RestoreBundle(context.Background(), r) // TODO: Get from req.Request.Context()
}

func (i TaskResource) previewGenerate(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewGenerate")
	defer span.End()
	go tasks.GeneratePreviews(context.Background(), nil) // detached background job; see trace attribution policy
}

func (i TaskResource) previewStop(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewStop")
	defer span.End()
	tasks.StopPreviewGeneration(ctx)
	resp.WriteHeader(http.StatusOK)
}

func (i TaskResource) previewStatus(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.previewStatus")
	defer span.End()
	resp.WriteHeaderAndEntity(http.StatusOK, tasks.GetPreviewQueueStatus(ctx))
}

func (i TaskResource) scrapeJAVR(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrapeJAVR")
	defer span.End()
	var r RequestScrapeJAVR
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.Query != "" {
		go tasks.ScrapeJAVR(context.Background(), r.Query, r.Scraper) // TODO: Get from req.Request.Context()
	}
}

func (i TaskResource) scrapeTPDB(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.scrapeTPDB")
	defer span.End()
	var r RequestScrapeTPDB
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	if r.ApiToken != "" && r.SceneUrl != "" {
		if err := common.ValidateOutboundURL(ctx, r.SceneUrl); err != nil {
			slog.WarnContext(ctx, "Rejected TPDB scene URL", "url", r.SceneUrl, "error", err)
			resp.WriteErrorString(http.StatusBadRequest, "scene URL is not allowed: "+err.Error())
			return
		}
		go tasks.ScrapeTPDB(context.Background(), strings.TrimSpace(r.ApiToken), strings.TrimSpace(r.SceneUrl)) // TODO: Get from req.Request.Context()
	}
}
func (i TaskResource) relink_alt_aource_scenes(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TaskResource.relink_alt_aource_scenes")
	defer span.End()
	go tasks.MatchAlternateSources(context.Background()) // detached background job; see trace attribution policy
}
