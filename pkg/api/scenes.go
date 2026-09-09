package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/document"
	index "github.com/blevesearch/bleve_index_api"
	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/go-test/deep"
	"github.com/mozillazg/go-slugify"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/tasks"
	"go.opentelemetry.io/otel/codes"
)

type RequestToggleList struct {
	SceneID string `json:"scene_id"`
	List    string `json:"list"`
}

type RequestSceneCuepoint struct {
	Track     *uint   `json:"track,omitempty"`
	Name      string  `json:"name"`
	TimeStart float64 `json:"time_start"`
	TimeEnd   float64 `json:"time_end"`
	Rating    float64 `json:"rating"`
}

type RequestSetSceneRating struct {
	Rating float64 `json:"rating"`
}

type RequestSelectScript struct {
	FileID uint `json:"file_id"`
}

type RequestCustomScene struct {
	SceneTitle string `json:"title"`
	SceneID    string `json:"id"`
	Filename   string `json:"filename"`
}

type RequestDeleteScene struct {
	SceneID uint `json:"scene_id"`
}

type RequestEditSceneDetails struct {
	Title        string   `json:"title"`
	Synopsis     string   `json:"synopsis"`
	Studio       string   `json:"studio"`
	Site         string   `json:"site"`
	SceneURL     string   `json:"scene_url"`
	ReleaseDate  string   `json:"release_date_text"`
	Cast         []string `json:"castArray"`
	Tags         []string `json:"tagsArray"`
	FilenamesArr string   `json:"filenames_arr"`
	Images       string   `json:"images"`
	CoverURL     string   `json:"cover_url"`
	IsMultipart  bool     `json:"is_multipart"`
	Duration     string   `json:"duration"`
}

type ResponseGetScenes struct {
	Results int            `json:"results"`
	Scenes  []models.Scene `json:"scenes"`
}

type ResponseGetFilters struct {
	Cast          []string        `json:"cast"`
	Tags          []string        `json:"tags"`
	Sites         []string        `json:"sites"`
	ReleaseMonths []string        `json:"release_month"`
	Volumes       []models.Volume `json:"volumes"`
	Attributes    []string        `json:"attributes"`
	Cuepoints     []string        `json:"cuepoints"`
}

type ResponseSceneSearchValue struct {
	FieldName  string `json:"fieldName"`
	FieldValue string `json:"fieldValue"`
}
type ResponseGetAlternateSources struct {
	Url            string `json:"url"`
	Icon           string `json:"site_icon"`
	ExternalSource string `json:"external_source"`
	ExternalId     string `json:"external_id"`
	ExternalData   string `json:"external_data"`
}

type SceneResource struct{}

func (i SceneResource) WebService() *restful.WebService {
	tags := []string{"Scene"}

	ws := new(restful.WebService)

	ws.Path("/api/scene").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("/filters").To(i.getFilters).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetFilters{}))

	ws.Route(ws.POST("/list").To(i.getScenes).
		Param(ws.PathParameter("file-id", "File ID").DataType("int")).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetScenes{}))

	ws.Route(ws.GET("/search").To(i.searchSceneIndex).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetScenes{}))

	ws.Route(ws.GET("/searchfields").To(i.getSearchFields).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetScenes{}))

	ws.Route(ws.POST("/create").To(i.createCustomScene).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/delete").To(i.deleteScene).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	ws.Route(ws.POST("/{scene-id}/cuepoint").To(i.addSceneCuepoint).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.DELETE("/{scene-id}/cuepoint/{cuepoint-id}").To(i.deleteSceneCuepoint).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.POST("/rate/{scene-id}").To(i.rateScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.POST("/selectscript/{scene-id}").To(i.selectScript).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.POST("/edit/{scene-id}").To(i.editScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.DELETE("/{scene-id}/preview").To(i.deleteScenePreview).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.POST("/toggle").To(i.toggleList).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetScenes{}))

	ws.Route(ws.GET("/{scene-id}").To(i.getScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Scene{}))

	ws.Route(ws.GET("/alternate_source/{scene-id}").To(i.getSceneAlternateSources).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(ResponseGetAlternateSources{}))

	return ws
}

func (i SceneResource) createCustomScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.createCustomScene")
	defer span.End()
	db, _ := models.GetDB(ctx)

	// Get request data
	var r RequestCustomScene
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	// Get scene id
	currentTime := time.Now()
	if r.SceneID == "" {
		slog.InfoContext(ctx, "SceneID missing from request")
		r.SceneID = "Custom-" + currentTime.Format("2006010215040506")
	}
	r.SceneID = slugify.Slugify(r.SceneID)

	// Construct custom scene
	var scene models.ScrapedScene
	scene.SceneID = r.SceneID
	scene.SceneType = "VR"
	scene.Title = r.SceneTitle
	scene.Studio = "Custom"
	scene.Site = "CustomVR"
	scene.HomepageURL = "http://localhost/" + scene.SceneID
	scene.Covers = append(scene.Covers, "http://localhost/dont_cause_errors")
	scene.Released = currentTime.Format("2006-01-02")
	if r.Filename != "" {
		scene.Filenames = append(scene.Filenames, r.Filename)
	}

	slog.InfoContext(ctx, "Creating custom scene", "scene_id", scene.SceneID, "title", scene.Title)

	// Create custom scene
	models.SceneCreateUpdateFromExternal(ctx, db, scene)

	// Return resulting scene
	var resultingScene models.Scene
	err = resultingScene.GetIfExist(ctx, scene.SceneID)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get scene", "error", err)
		return
	}

	// Update search index with new scene
	scenes := []models.Scene{resultingScene}
	tasks.IndexScenes(ctx, &scenes)

	resp.WriteHeaderAndEntity(http.StatusOK, resultingScene)
}

func (i SceneResource) deleteScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.deleteScene")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var r RequestDeleteScene
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var scene models.Scene
	scene, err = gorm.G[models.Scene](db).Where("id = ?", r.SceneID).First(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to find scene", "error", err)
		return
	}

	files, _ := scene.GetFiles(ctx)
	for _, file := range files {
		file.SceneID = 0
		file.Save(ctx)
	}
	gorm.G[models.Scene](db).Where("id = ?", scene.ID).Delete(ctx)
	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

// queryFilters returns the distinct sites, tags, cast members and release
// months (YYYY-MM) across scenes matching the optional availability filters.
// It uses DISTINCT/aggregate queries instead of preloading full scene rows
// with all associations.
func queryFilters(ctx context.Context, db *gorm.DB, isAvailable, isAccessible *bool) (outSites, outTags, outCast, outRelease []string) {
	ctx, span := XBVRTrace.Start(ctx, "api.queryFilters")
	defer span.

		// Table("scenes") bypasses gorm's soft-delete scope, so exclude
		// deleted scenes explicitly — otherwise filter lists include
		// sites/tags/cast that only exist on soft-deleted scenes
		End()
	availabilityFilter := func(q *gorm.DB) *gorm.DB {

		q = q.Where("scenes.deleted_at IS NULL")
		if isAvailable != nil {
			q = q.Where("scenes.is_available = ?", *isAvailable)
		}
		if isAccessible != nil {
			q = q.Where("scenes.is_accessible = ?", *isAccessible)
		}
		return q
	}

	// Available sites
	outSites = []string{}
	availabilityFilter(db.Table("scenes")).
		Where("scenes.site <> ''").
		Pluck("DISTINCT scenes.site", &outSites)

	// Available tags
	outTags = []string{}
	availabilityFilter(db.Table("scenes")).
		Joins("join scene_tags on scene_tags.scene_id = scenes.id").
		Joins("join tags on tags.id = scene_tags.tag_id").
		Where("tags.name <> ''").
		Pluck("DISTINCT tags.name", &outTags)

	// Available actors
	outCast = []string{}
	availabilityFilter(db.Table("scenes")).
		Joins("join scene_cast on scene_cast.scene_id = scenes.id").
		Joins("join actors on actors.id = scene_cast.actor_id").
		Where("actors.name <> ''").
		Pluck("DISTINCT actors.name", &outCast)

	// Available release dates (YYYY-MM)
	outRelease = []string{}
	monthExpr := "strftime('%Y-%m', scenes.release_date)"
	if db.Dialector.Name() == "mysql" {
		monthExpr = "DATE_FORMAT(scenes.release_date, '%Y-%m')"
	}
	availabilityFilter(db.Table("scenes")).
		Pluck("DISTINCT "+monthExpr, &outRelease)

	return outSites, outTags, outCast, outRelease
}

func (i SceneResource) getFilters(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.getFilters")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var isAvailable, isAccessible *bool
	if v := req.QueryParameter("is_available"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			isAvailable = &b
		}
	}
	if v := req.QueryParameter("is_accessible"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			isAccessible = &b
		}
	}

	outSites, outTags, outCast, outRelease := queryFilters(ctx, db, isAvailable, isAccessible)

	// Volumes
	var outVolumes []models.Volume
	db.Model(&models.Volume{}).Find(&outVolumes)

	// supported attributes
	var outAttributes []string
	outAttributes = append(outAttributes, "Multiple Video Files")
	outAttributes = append(outAttributes, "Single Video File")
	outAttributes = append(outAttributes, "Multiple Script Files")
	outAttributes = append(outAttributes, "Single Script File")
	outAttributes = append(outAttributes, "Has Hsp File")
	outAttributes = append(outAttributes, "Has Subtitles File")
	outAttributes = append(outAttributes, "Is Favourite")
	outAttributes = append(outAttributes, "Is Scripted")
	outAttributes = append(outAttributes, "Missing")
	outAttributes = append(outAttributes, "Is Passthrough")
	outAttributes = append(outAttributes, "Is Alpha Passthrough")
	outAttributes = append(outAttributes, "In Watchlist")
	outAttributes = append(outAttributes, "In Wishlist")
	outAttributes = append(outAttributes, "Has Rating")
	outAttributes = append(outAttributes, "Has Cuepoints")
	outAttributes = append(outAttributes, "Has Simple Cuepoints")
	outAttributes = append(outAttributes, "Has HSP Cuepoints")
	outAttributes = append(outAttributes, "In Trailer List")
	outAttributes = append(outAttributes, "Has Preview")
	outAttributes = append(outAttributes, "Has Subscription")
	outAttributes = append(outAttributes, "Rating 0")
	outAttributes = append(outAttributes, "Rating .5")
	outAttributes = append(outAttributes, "Rating 1")
	outAttributes = append(outAttributes, "Rating 1.5")
	outAttributes = append(outAttributes, "Rating 2")
	outAttributes = append(outAttributes, "Rating 2.5")
	outAttributes = append(outAttributes, "Rating 3")
	outAttributes = append(outAttributes, "Rating 3.5")
	outAttributes = append(outAttributes, "Rating 4")
	outAttributes = append(outAttributes, "Rating 4.5")
	outAttributes = append(outAttributes, "Rating 5")
	outAttributes = append(outAttributes, "Cast 1")
	outAttributes = append(outAttributes, "Cast 2")
	outAttributes = append(outAttributes, "Cast 3")
	outAttributes = append(outAttributes, "Cast 4")
	outAttributes = append(outAttributes, "Cast 5")
	outAttributes = append(outAttributes, "Cast 6+")
	outAttributes = append(outAttributes, "No Actor/Cast")
	outAttributes = append(outAttributes, "Flat video")
	outAttributes = append(outAttributes, "FOV: 180°")
	outAttributes = append(outAttributes, "FOV: 190°")
	outAttributes = append(outAttributes, "FOV: 200°")
	outAttributes = append(outAttributes, "FOV: 220°")
	outAttributes = append(outAttributes, "FOV: 360°")
	outAttributes = append(outAttributes, "Projection Perspective")
	outAttributes = append(outAttributes, "Projection Equirectangular")
	outAttributes = append(outAttributes, "Projection Equirectangular360")
	outAttributes = append(outAttributes, "Projection Fisheye")
	outAttributes = append(outAttributes, "Mono")
	outAttributes = append(outAttributes, "Top/Bottom")
	outAttributes = append(outAttributes, "Side by Side")
	outAttributes = append(outAttributes, "MKX200")
	outAttributes = append(outAttributes, "MKX220")
	outAttributes = append(outAttributes, "VRCA220")
	outAttributes = append(outAttributes, "Has No Cup Size")
	outAttributes = append(outAttributes, "Has AA Cup Size")
	outAttributes = append(outAttributes, "Has A Cup Size")
	outAttributes = append(outAttributes, "Has B Cup Size")
	outAttributes = append(outAttributes, "POVR Scraper")
	outAttributes = append(outAttributes, "SLR Scraper")
	outAttributes = append(outAttributes, "Has Image")
	outAttributes = append(outAttributes, "VRPHub Scraper")
	outAttributes = append(outAttributes, "VRPorn Scraper")
	outAttributes = append(outAttributes, "RealVR Scraper")
	outAttributes = append(outAttributes, "Stashdb Linked")
	outAttributes = append(outAttributes, "Has Script Download")
	outAttributes = append(outAttributes, "Has AI Generated Script")
	outAttributes = append(outAttributes, "Has Human Generated Script")
	outAttributes = append(outAttributes, "Has Favourite Actor")
	outAttributes = append(outAttributes, "Has Actor in Watchlist")
	outAttributes = append(outAttributes, "Available from Alternate Sites")
	outAttributes = append(outAttributes, "Available from POVR")
	outAttributes = append(outAttributes, "Available from VRPorn")
	outAttributes = append(outAttributes, "Available from RealVR")
	outAttributes = append(outAttributes, "Available from SLR")
	outAttributes = append(outAttributes, "Multiple Scenes Available at an Alternate Site")
	type Results struct {
		Result string
	}
	var results []Results
	// resolutions
	switch db.Dialector.Name() {
	case "mysql":
		db.Table("files").Select("distinct case when  video_projection = '360_tb' then (video_width+499)*2 div 1000 else (video_width+499) div 1000 end as result").
			Where("`type`='video'").
			Order("case when  video_projection = '360_tb' then (video_width+499)*2 div 1000 else (video_width+499) div 1000 end").
			Find(&results)

	case "sqlite":
		db.Table("files").Select("distinct case when video_projection = '360_tb' then (video_width+499)*2 / 1000 else (video_width+499) / 1000 end as result").
			Where("`type`='video'").
			Order("case when video_projection = '360_tb' then (video_width+499)*2 / 1000 else (video_width+499) / 1000 end").
			Find(&results)
	}

	for _, r := range results {
		outAttributes = append(outAttributes, "Resolution "+r.Result+"K")
	}

	// frame rates
	db.Table("files").Select("distinct video_avg_frame_rate_val as result").
		Where("`type`='video'").
		Order("video_avg_frame_rate_val").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Frame Rate "+r.Result+" fps")
	}

	// codec
	db.Table("files").Select("distinct video_codec_name as result").
		Where("`type`='video'").
		Order("video_codec_name").
		Find(&results)
	for _, r := range results {
		outAttributes = append(outAttributes, "Codec "+r.Result)
	}

	// cuepoints
	var outCuepoints []string
	db.Table("scene_cuepoints").Select("distinct name as result").
		Order("name").
		Find(&results)
	for _, r := range results {
		outCuepoints = append(outCuepoints, r.Result)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, ResponseGetFilters{
		Tags:          outTags,
		Cast:          outCast,
		Sites:         outSites,
		ReleaseMonths: outRelease,
		Volumes:       outVolumes,
		Attributes:    outAttributes,
		Cuepoints:     outCuepoints,
	})
}

func (i SceneResource) getScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.getScene")
	defer span.End()
	var scene models.Scene

	if strings.Contains(req.PathParameter("scene-id"), "-") {
		scene.GetIfExist(ctx, req.PathParameter("scene-id"))
	} else {
		id, err := strconv.Atoi(req.PathParameter("scene-id"))
		if err != nil {
			slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
			return
		}
		_ = scene.GetIfExistByPK(ctx, uint(id))
	}

	// Per-scene DeoVR deeplink token for the scene page's "Open in DeoVR"
	// link. Empty (and omitted from JSON) when player auth is disabled.
	if scene.ID != 0 {
		scene.DeoVRDeeplinkToken = config.DeoVRDeeplinkToken(ctx, scene.ID)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) deleteScenePreview(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.deleteScenePreview")
	defer span.End()
	var scene models.Scene
	db, _ := models.GetDB(ctx)

	id, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		resp.WriteError(http.StatusBadRequest, err)
		return
	}

	if _, err := gorm.G[models.Scene](db).Where("id = ?", id).First(ctx); err != nil {
		slog.ErrorContext(ctx, "Failed to find scene", "error", err)
		resp.WriteError(http.StatusNotFound, err)
		return
	}

	previewFile := filepath.Join(common.VideoPreviewDir, scene.SceneID+".mp4")
	if err := os.Remove(previewFile); err != nil && !os.IsNotExist(err) {
		slog.ErrorContext(ctx, "Failed to remove preview file", "error", err)
		resp.WriteError(http.StatusInternalServerError, err)
		return
	}

	scene.HasVideoPreview = false
	scene.Save(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) getScenes(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.getScenes")
	defer span.End()
	var r models.RequestSceneList
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	out := models.QueryScenes(ctx, r, true)
	resp.WriteHeaderAndEntity(http.StatusOK, out)
}

func (i SceneResource) toggleList(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.toggleList")
	defer span.End()
	var r RequestToggleList
	err := req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	if r.SceneID == "" && r.List == "" {
		return
	}

	var scene models.Scene
	err = scene.GetIfExist(ctx, r.SceneID)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get scene", "error", err)
		return
	}

	if r.List == "watchlist" {
		scene.Watchlist = !scene.Watchlist
	}

	if r.List == "trailerlist" {
		scene.Trailerlist = !scene.Trailerlist
	}

	if r.List == "favourite" {
		scene.Favourite = !scene.Favourite
	}

	if r.List == "needs_update" {
		scene.NeedsUpdate = !scene.NeedsUpdate
	}

	if r.List == "watched" {
		scene.IsWatched = !scene.IsWatched
	}

	if r.List == "is_hidden" {
		scene.IsHidden = !scene.IsHidden
	}

	if r.List == "wishlist" && !scene.IsAvailable {
		scene.Wishlist = !scene.Wishlist
	}

	scene.Save(ctx)
}

func (i SceneResource) getSearchFields(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.getSearchFields")
	defer span.End()
	q := req.QueryParameter("q")
	var results []ResponseSceneSearchValue

	db, _ := models.GetDB(ctx)

	if models.CheckLock(ctx, "index") {
		results = append(results, ResponseSceneSearchValue{"Error", "Search indexes locked - reindex in progress"})
		resp.WriteHeaderAndEntity(http.StatusOK, results)
		return
	}

	idx, err := tasks.GetSharedIndex(ctx, "scenes")
	if err != nil {
		results = append(results, ResponseSceneSearchValue{"Error opening indexs", err.Error()})
		resp.WriteHeaderAndEntity(http.StatusOK, results)
		return
	}

	var scene models.Scene
	scene, _ = gorm.G[models.Scene](db).Where("id = ?", q).First(ctx)

	doc, err := idx.Bleve.Document(scene.SceneID)
	if err != nil {
		slog.InfoContext(ctx, "Scene not found", "scene_id", scene.SceneID)
	}

	if doc == nil {
		slog.InfoContext(ctx, "No search details found", "scene_id", scene.SceneID)
	} else {
		fieldValue := ""
		doc.VisitFields(func(field index.Field) {
			switch ft := field.(type) {
			case *document.DateTimeField:
				dt, _, _ := ft.DateTime()
				fieldValue = dt.Format("2006-01-02 15:04:05")
			case *document.TextField:
				fieldValue = ft.Text()
			case *document.NumericField:
				num, _ := ft.Number()
				fieldValue = strconv.FormatFloat(num, 'f', -1, 64)
			default:
				fieldValue = "Unknown format"
			}
			results = append(results, ResponseSceneSearchValue{
				FieldName:  field.Name(),
				FieldValue: fieldValue,
			})
		})
	}
	resp.WriteHeaderAndEntity(http.StatusOK, results)
}

func (i SceneResource) searchSceneIndex(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.searchSceneIndex")
	defer span.End()
	q := req.QueryParameter("q")

	db, _ := models.GetDB(ctx)
	var scenes []models.Scene

	if strings.HasPrefix(q, "http") {
		// if searching for a link, see if it is in the external ref table for scene alternate source
		var scene models.Scene
		splits := strings.Split(q, "?")
		q = splits[0]

		// see if the url matches a scrapped scene
		scene.GetIfExistURL(ctx, q)
		if scene.ID != 0 {
			scenes = append(scenes, scene)
		}
	}

	// if searching for a path/filename
	lastslash := strings.LastIndex(q, "\\")
	path := ""
	filename := q
	if lastslash > -1 {
		path = strings.ReplaceAll(q[:lastslash], "\\", "_") // change backslash to _, backslash doesn't seem to work with SQL Like, replace with _ (single character)
		filename = q[lastslash+1:]
	}

	var fileScenes []models.File
	if path != "" {
		db.Where("path like ? and filename like ? and scene_id > 0", "%"+path+"%", "%"+filename+"%").Find(&fileScenes)
	} else {
		db.Where("filename like ? and scene_id > 0", "%"+filename+"%").Find(&fileScenes)
	}

	for _, file := range fileScenes {
		var scene models.Scene
		scene.GetIfExistByPK(ctx, file.SceneID)
		if scene.ID != 0 {
			scenes = append(scenes, scene)
		}
	}

	// search bleve search indexes
	idx, err := tasks.GetSharedIndex(ctx, "scenes")
	if err != nil {
		slog.ErrorContext(ctx, "Failed to open search index", "error", err)
		return
	}
	if strings.HasPrefix(q, "http") {
		// if searching for a link, see if it is in the external ref table for scene alternate source
		var extref models.ExternalReference
		var scene models.Scene
		splits := strings.Split(q, "?")
		q = splits[0]

		// see if the url matches a scrapped scene
		scene.GetIfExistURL(ctx, q)
		if scene.ID != 0 {
			scenes = append(scenes, scene)
		} else {
			db.Preload("XbvrLinks").Where("(external_source like 'alternate scene %' or external_source = 'stashdb scene') and external_url = ?", q).First(&extref)
			for _, link := range extref.XbvrLinks {
				if link.InternalTable == "scenes" {
					scene.GetIfExistByPK(ctx, link.InternalDbId)
					scenes = append(scenes, scene)
				}
			}
		}
	}

	// The index analyzer splits on apostrophes ("Sister's" -> "sister", "s"), so a query
	// keeping the apostrophe ("Sister's") or dropping it ("Sisters") never lines up with
	// the indexed terms. Normalising apostrophes to spaces ("Sister s") matches how titles
	// are tokenised, which is what filename-derived match queries need.
	bleveQuery := strings.NewReplacer("'", " ", "’", " ", "`", " ").Replace(q)
	query := bleve.NewQueryStringQuery(bleveQuery)

	searchRequest := bleve.NewSearchRequest(query)
	searchRequest.Fields = []string{"Id", "title", "cast", "site", "description"}
	searchRequest.IncludeLocations = true
	searchRequest.From = 0
	searchRequest.Size = 25
	searchRequest.SortBy([]string{"-_score"})

	searchResults, err := idx.Bleve.Search(searchRequest)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to search index", "error", err)
		return
	}

	// batch-load hit scenes instead of one query (with preloads) per hit
	hitIDs := make([]string, 0, len(searchResults.Hits))
	for _, v := range searchResults.Hits {
		hitIDs = append(hitIDs, v.ID)
	}
	hitScenes, err := models.GetIfExistBySceneIDs(ctx, hitIDs)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load hit scenes", "error", err)
		return
	}
	bySceneID := make(map[string]models.Scene, len(hitScenes))
	for _, s := range hitScenes {
		bySceneID[s.SceneID] = s
	}

	for _, v := range searchResults.Hits {
		scene, ok := bySceneID[v.ID]
		if !ok {
			continue
		}

		scene.Score = v.Score
		scenes = append(scenes, scene)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, ResponseGetScenes{Results: len(scenes), Scenes: scenes})
}

func (i SceneResource) addSceneCuepoint(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.addSceneCuepoint")
	defer span.End()
	sceneId, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		return
	}

	var r RequestSceneCuepoint
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var scene models.Scene
	err = scene.GetIfExistByPK(ctx, uint(sceneId))
	if err == nil {
		t := models.SceneCuepoint{
			SceneID:   scene.ID,
			TimeStart: r.TimeStart,
			TimeEnd:   r.TimeEnd,
			Name:      r.Name,
			Track:     r.Track,
			Rating:    r.Rating,
		}
		t.Save(ctx)

		scene.GetIfExistByPK(ctx, uint(sceneId))
	}

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) deleteSceneCuepoint(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.deleteSceneCuepoint")
	defer span.End()
	sceneId, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		return
	}

	cuepointId, err := strconv.Atoi(req.PathParameter("cuepoint-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse cuepoint id", "error", err)
		return
	}

	db, _ := models.GetDB(ctx)

	_, err = gorm.G[models.SceneCuepoint](db).Where("id = ?", cuepointId).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		resp.WriteHeader(http.StatusNotFound)
		return
	}

	// single delete, scoped to the owning scene
	gorm.G[models.SceneCuepoint](db).Where("id = ? AND scene_id = ?", cuepointId, sceneId).Delete(ctx)

	var scene models.Scene
	_ = scene.GetIfExistByPK(ctx, uint(sceneId))

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) rateScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.rateScene")
	defer span.End()
	sceneId, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		return
	}

	var r RequestSetSceneRating
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var scene models.Scene
	err = scene.GetIfExistByPK(ctx, uint(sceneId))
	if err == nil {
		scene.StarRating = r.Rating
		scene.Save(ctx)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) selectScript(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.selectScript")
	defer span.End()
	sceneId, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		return
	}

	var r RequestSelectScript
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var scene models.Scene
	var files []models.File
	err = scene.GetIfExistByPK(ctx, uint(sceneId))
	if err == nil {
		files, err = scene.GetScriptFiles(ctx)
		if err == nil {
			for _, file := range files {
				if file.ID == r.FileID && !file.IsSelectedScript {
					file.IsSelectedScript = true
					file.Save(ctx)
				} else if file.ID != r.FileID && file.IsSelectedScript {
					file.IsSelectedScript = false
					file.Save(ctx)
				}
			}
		}
		_ = scene.GetIfExistByPK(ctx, uint(sceneId))
	}

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

func (i SceneResource) editScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.editScene")
	defer span.End()
	sceneId, err := strconv.Atoi(req.PathParameter("scene-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
		return
	}

	var r RequestEditSceneDetails
	err = req.ReadEntity(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	scene, err := ApplySceneEdit(ctx, uint(sceneId), r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to apply scene edit", "error", err)
		return
	}

	resp.WriteHeaderAndEntity(http.StatusOK, scene)
}

// ApplySceneEdit applies scene detail edits (as sent by the EditScene modal)
// to an existing scene, records edit actions for changed fields, saves and
// re-indexes the scene. Returns the updated scene.
func ApplySceneEdit(ctx context.Context, sceneID uint, r RequestEditSceneDetails) (ret1 models.Scene, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "api.ApplySceneEdit")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	var scene models.Scene
	db, _ := models.GetDB(ctx)
	err := scene.GetIfExistByPK(ctx, sceneID)
	if err != nil {
		return scene, err
	}
	if scene.Title != r.Title {
		scene.Title = r.Title
		models.AddAction(ctx, scene.SceneID, "edit", "title", r.Title)
	}
	if scene.Synopsis != r.Synopsis {
		scene.Synopsis = r.Synopsis
		models.AddAction(ctx, scene.SceneID, "edit", "synopsis", r.Synopsis)
	}
	if scene.Studio != r.Studio {
		scene.Studio = r.Studio
		models.AddAction(ctx, scene.SceneID, "edit", "studio", r.Studio)
	}
	if scene.Site != r.Site {
		scene.Site = r.Site
		models.AddAction(ctx, scene.SceneID, "edit", "site", r.Site)
	}
	if scene.SceneURL != r.SceneURL {
		scene.SceneURL = r.SceneURL
		models.AddAction(ctx, scene.SceneID, "edit", "scene_url", r.SceneURL)
	}
	if scene.ReleaseDateText != r.ReleaseDate {
		scene.ReleaseDateText = r.ReleaseDate
		scene.ReleaseDate, _ = time.Parse("2006-01-02", r.ReleaseDate)
		models.AddAction(ctx, scene.SceneID, "edit", "release_date_text", r.ReleaseDate)
	}
	if scene.FilenamesArr != r.FilenamesArr {
		scene.FilenamesArr = r.FilenamesArr
		models.AddAction(ctx, scene.SceneID, "edit", "filenames_arr", r.FilenamesArr)
	}
	if scene.Images != r.Images {
		scene.Images = r.Images
		models.AddAction(ctx, scene.SceneID, "edit", "images", r.Images)
	}
	if scene.CoverURL != r.CoverURL {
		scene.CoverURL = r.CoverURL
		models.AddAction(ctx, scene.SceneID, "edit", "cover_url", r.CoverURL)
	}
	if scene.IsMultipart != r.IsMultipart {
		scene.IsMultipart = r.IsMultipart
		models.AddAction(ctx, scene.SceneID, "edit", "is_multipart", strconv.FormatBool(r.IsMultipart))
	}
	if strconv.Itoa(scene.Duration) != r.Duration {
		scene.Duration, _ = strconv.Atoi(r.Duration)
		models.AddAction(ctx, scene.SceneID, "edit", "duration", r.Duration)
	}
	ProcessTagChanges(ctx, &scene, &r.Tags, db)

	newCast := make([]models.Actor, 0)
	for _, v := range r.Cast {
		nc := models.Actor{Name: v}
		if got, err := gorm.G[models.Actor](db).Where("name = ?", v).First(ctx); err == nil {
			nc = got
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = gorm.G[models.Actor](db).Create(ctx, &nc)
		}
		newCast = append(newCast, nc)
	}

	diffs := deep.Equal(scene.Cast, newCast)
	if len(diffs) > 0 {
		exactDifferences := getCastDifferences(ctx, scene.Cast, newCast)
		for _, v := range exactDifferences {
			models.AddAction(ctx, scene.SceneID, "edit", "cast", v)
		}

		for _, v := range scene.Cast {
			db.Model(&scene).Association("Cast").Delete(&v)
		}

		for _, v := range newCast {
			db.Model(&scene).Association("Cast").Append(&v)
		}
	}

	scene.Save(ctx)

	// Update search index with new data
	scenes := []models.Scene{scene}
	tasks.IndexScenes(ctx, &scenes)

	return scene, nil
}

func getTagDifferences(ctx context.Context, arr1, arr2 []models.Tag) []string {
	ctx, span := XBVRTrace.Start(ctx, "api.getTagDifferences")
	defer span.End()
	output := make([]string, 0)
	for _, v := range arr1 {
		if !tagsContains(ctx, arr2, v) {
			output = append(output, fmt.Sprintf("-%v", v.Name))
		}
	}
	for _, v := range arr2 {
		if !tagsContains(ctx, arr1, v) {
			output = append(output, fmt.Sprintf("+%v", v.Name))
		}
	}
	return output
}

func getCastDifferences(ctx context.Context, arr1, arr2 []models.Actor) []string {
	ctx, span := XBVRTrace.Start(ctx, "api.getCastDifferences")
	defer span.End()
	output := make([]string, 0)
	for _, v := range arr1 {
		if !castContains(ctx, arr2, v) {
			output = append(output, fmt.Sprintf("-%v", v.Name))
		}
	}
	for _, v := range arr2 {
		if !castContains(ctx, arr1, v) {
			output = append(output, fmt.Sprintf("+%v", v.Name))
		}
	}
	return output
}

func tagsContains(ctx context.Context, arr []models.Tag, val interface{}) bool {
	ctx, span := XBVRTrace.Start(ctx, "api.tagsContains")
	defer span.End()
	for _, v := range arr {
		diffs := deep.Equal(v, val)
		if len(diffs) == 0 {
			return true
		}
	}
	return false
}

func castContains(ctx context.Context, arr []models.Actor, val interface{}) bool {
	ctx, span := XBVRTrace.Start(ctx, "api.castContains")
	defer span.End()
	for _, v := range arr {
		diffs := deep.Equal(v, val)
		if len(diffs) == 0 {
			return true
		}
	}
	return false
}

func ProcessTagChanges(ctx context.Context, scene *models.Scene, tags *[]string, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "api.ProcessTagChanges")
	defer span.End()
	var diffs []string

	newTags := make([]models.Tag, 0)
	for _, v := range *tags {
		tagClean := models.ConvertTag(ctx, v)
		if tagClean == "" {
			continue
		}
		nt := models.Tag{Name: tagClean}
		if got, err := gorm.G[models.Tag](db).Where("name = ?", tagClean).First(ctx); err == nil {
			nt = got
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			_ = gorm.G[models.Tag](db).Create(ctx, &nt)
		}
		newTags = append(newTags, nt)
	}

	diffs = deep.Equal(scene.Tags, newTags)
	if len(diffs) > 0 {
		exactDifferences := getTagDifferences(ctx, scene.Tags, newTags)
		for _, v := range exactDifferences {
			models.AddAction(ctx, scene.SceneID, "edit", "tags", v)
		}

		for _, v := range scene.Tags {
			db.Model(&scene).Association("Tags").Delete(&v)
		}

		for _, v := range newTags {
			db.Model(&scene).Association("Tags").Append(&v)
		}
	}
}
func (i SceneResource) getSceneAlternateSources(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.SceneResource.getSceneAlternateSources")
	defer span.End()
	var extref models.ExternalReferenceLink
	var refs []models.ExternalReferenceLink
	var ressults []ResponseGetAlternateSources

	if strings.Contains(req.PathParameter("scene-id"), "-") {
		refs = extref.FindByInternalName(ctx, "scenes", req.PathParameter("scene-id"))
	} else {
		id, err := strconv.Atoi(req.PathParameter("scene-id"))
		if err != nil {
			slog.ErrorContext(ctx, "Failed to parse scene id", "error", err)
			return
		}
		refs = extref.FindByInternalID(ctx, "scenes", uint(id))
	}

	for _, ref := range refs {
		var altscene models.SceneAlternateSource
		var site models.Site

		if ref.ExternalSource == "stashdb scene" {
			ressults = append(ressults, ResponseGetAlternateSources{Url: ref.ExternalReference.ExternalURL, Icon: "https://guidelines.stashdb.org/favicon.ico", ExternalSource: ref.ExternalReference.ExternalSource, ExternalId: ref.ExternalReference.ExternalId, ExternalData: ref.ExternalReference.ExternalData})
		} else {
			json.Unmarshal([]byte(ref.ExternalReference.ExternalData), &altscene)
			site.GetIfExist(ctx, altscene.Scene.ScraperId)
			ressults = append(ressults, ResponseGetAlternateSources{Url: ref.ExternalReference.ExternalURL, Icon: site.AvatarURL, ExternalSource: ref.ExternalReference.ExternalSource, ExternalId: ref.ExternalReference.ExternalId, ExternalData: ref.ExternalReference.ExternalData})
		}
	}

	resp.WriteHeaderAndEntity(http.StatusOK, ressults)
}
