package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/dustin/go-humanize"
	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/markphelps/optional"
	"github.com/tidwall/gjson"
	. "github.com/xbapps/xbvr/pkg/otel"
	"golang.org/x/crypto/bcrypt"

	"github.com/xbapps/xbvr/pkg/authlog"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/session"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type DeoLibrary struct {
	Scenes     []DeoListScenes `json:"scenes"`
	Authorized string          `json:"authorized"`
}

type DeoListScenes struct {
	Name string        `json:"name"`
	List []DeoListItem `json:"list"`
}

type DeoListItem struct {
	Title        string `json:"title"`
	VideoLength  uint   `json:"videoLength"`
	ThumbnailURL string `json:"thumbnailUrl"`
	VideoURL     string `json:"video_url"`
}

type DeoSceneTimestamp struct {
	TS   uint   `json:"ts"`
	Name string `json:"name"`
}

type DeoScene struct {
	ID               uint                 `json:"id"`
	Title            string               `json:"title"`
	Authorized       uint                 `json:"authorized"`
	Description      string               `json:"description"`
	Date             int64                `json:"date"`
	Paysite          DeoScenePaysite      `json:"paysite"`
	IsFavorite       bool                 `json:"isFavorite"`
	IsScripted       bool                 `json:"isScripted"`
	IsWatchlist      bool                 `json:"isWatchlist"`
	Is3D             bool                 `json:"is3d"`
	ThumbnailURL     string               `json:"thumbnailUrl"`
	RatingAvg        float64              `json:"rating_avg"`
	ScreenType       string               `json:"screenType"`
	StereoMode       string               `json:"stereoMode"`
	VideoLength      int                  `json:"videoLength"`
	VideoThumbnail   string               `json:"videoThumbnail"`
	VideoPreview     string               `json:"videoPreview,omitempty"`
	Encodings        []DeoSceneEncoding   `json:"encodings"`
	EncodingsSpatial []DeoSceneEncoding   `json:"encodings_spatial"`
	Timestamps       []DeoSceneTimestamp  `json:"timeStamps"`
	Actors           []DeoSceneActor      `json:"actors"`
	Categories       []DeoSceneCategory   `json:"categories,omitempty"`
	Fleshlight       []DeoSceneScriptFile `json:"fleshlight,omitempty"`
	HSProfile        []DeoSceneHSPFile    `json:"hsp,omitempty"`
	FullVideoReady   bool                 `json:"fullVideoReady"`
	FullAccess       bool                 `json:"fullAccess"`
}

type DeoSceneActor struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type DeoSceneCategory struct {
	Tag DeoSceneTag `json:"tag"`
}

type DeoSceneTag struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type DeoScenePaysite struct {
	ID         uint   `json:"id"`
	Name       string `json:"name"`
	Is3rdParty bool   `json:"is3rdParty"`
}

type DeoSceneEncoding struct {
	Name         string                `json:"name"`
	VideoSources []DeoSceneVideoSource `json:"videoSources"`
}

type DeoSceneVideoSource struct {
	Resolution int    `json:"resolution"`
	Height     int    `json:"height"`
	Width      int    `json:"width"`
	Size       int64  `json:"size"`
	URL        string `json:"url"`
}

type DeoSceneScriptFile struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type DeoSceneHSPFile struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type DeoSceneChromaKey struct {
	Enabled   string  `json:"enabled"`
	HasAlpha  string  `json:"hasAlpha"`
	H         float64 `json:"h"`
	Opacity   float64 `json:"opacity"`
	S         float64 `json:"s"`
	Threshold float64 `json:"threshold"`
	V         float64 `json:"v"`
}

type DeoScenePassthrough struct {
	ID               uint                 `json:"id"`
	Title            string               `json:"title"`
	Authorized       uint                 `json:"authorized"`
	Description      string               `json:"description"`
	Date             int64                `json:"date"`
	Paysite          DeoScenePaysite      `json:"paysite"`
	IsFavorite       bool                 `json:"isFavorite"`
	IsScripted       bool                 `json:"isScripted"`
	IsWatchlist      bool                 `json:"isWatchlist"`
	Is3D             bool                 `json:"is3d"`
	ThumbnailURL     string               `json:"thumbnailUrl"`
	RatingAvg        float64              `json:"rating_avg"`
	ScreenType       string               `json:"screenType"`
	StereoMode       string               `json:"stereoMode"`
	VideoLength      int                  `json:"videoLength"`
	VideoThumbnail   string               `json:"videoThumbnail"`
	VideoPreview     string               `json:"videoPreview,omitempty"`
	Encodings        []DeoSceneEncoding   `json:"encodings"`
	EncodingsSpatial []DeoSceneEncoding   `json:"encodings_spatial"`
	Timestamps       []DeoSceneTimestamp  `json:"timeStamps"`
	Actors           []DeoSceneActor      `json:"actors"`
	Categories       []DeoSceneCategory   `json:"categories,omitempty"`
	Fleshlight       []DeoSceneScriptFile `json:"fleshlight,omitempty"`
	HSProfile        []DeoSceneHSPFile    `json:"hsp,omitempty"`
	FullVideoReady   bool                 `json:"fullVideoReady"`
	FullAccess       bool                 `json:"fullAccess"`
	ChromaKey        DeoSceneChromaKey    `json:"chromakey"`
}

func isDeoAuthEnabled(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "api.isDeoAuthEnabled")
	defer span.End()
	if config.Config.Interfaces.DeoVR.AuthEnabled &&
		config.Config.Interfaces.DeoVR.Username != "" &&
		config.Config.Interfaces.DeoVR.Password != "" {
		return true
	} else {
		return false
	}
}

// setPlayerSessionCookie mints the Web UI session cookie after a successful
// native player login. The token is stable, so re-setting it on every
// authenticated request is idempotent and self-heals the shared cookie jar
// after a server restart. No-op when player auth is disabled; clients that
// ignore Set-Cookie are unaffected. Marks the auth log entry accordingly.
func setPlayerSessionCookie(ctx context.Context, e *authlog.Entry, resp *restful.Response) {
	ctx, span := XBVRTrace.Start(ctx, "api.setPlayerSessionCookie")
	defer span.End()
	cookie := config.PlayerSessionCookie(ctx)
	if cookie == nil {
		return
	}
	http.SetCookie(resp.ResponseWriter, cookie)
	e.CookieMinted = true
}

func getProto(ctx context.Context, req *restful.Request) string {
	ctx,
		// If XBVR is being run behind a reverse proxy, we will use the industry
		// standard header X-Forwarded-Proto to set the correct protocol (HTTP or HTTPS)
		// for the generated links.
		span := XBVRTrace.Start(ctx, "api.getProto")
	defer span.End()

	proto := req.Request.Header.Get("X-Forwarded-Proto")
	if proto == "" {
		proto = "http"
	}
	return proto
}

func setDeoPlayerHost(ctx context.Context, req *restful.Request) {
	ctx, span := XBVRTrace.Start(ctx, "api.setDeoPlayerHost")
	defer span.End()
	deoIP := req.Request.RemoteAddr
	lastColon := strings.LastIndex(deoIP, ":")

	if lastColon != -1 {
		deoIP = deoIP[:lastColon]
	}
	if deoIP != session.DeoPlayerHost {
		slog.InfoContext(ctx, "DeoVR Player connecting", "addr", deoIP)
		session.DeoPlayerHost = deoIP
		session.DeoRequestHost = getProto(ctx, req) + "://" + req.Request.Host
	}
}

func restfulAuthFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.restfulAuthFilter")
	defer span.End()
	// Buffer the raw body for the auth log and restore it for downstream
	// consumers (BodyParameter reads the form body).
	var rawBody []byte
	if req.Request.Body != nil && req.Request.Body != http.NoBody {
		rawBody, _ = io.ReadAll(req.Request.Body)
		req.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
	}
	e := authlog.Start(ctx, "deovr", req.Request, rawBody)
	defer e.Done()

	if isDeoAuthEnabled(ctx) {
		authState := "0"

		username, _ := req.BodyParameter("login")
		password, _ := req.BodyParameter("password")

		if username != "" && password != "" {
			cmpErr := bcrypt.CompareHashAndPassword([]byte(config.Config.Interfaces.DeoVR.Password), []byte(password))
			if username == config.Config.Interfaces.DeoVR.Username && cmpErr == nil {
				authState = "1"
			} else {
				authState = "-1"
			}
		}

		e.AuthMethod = "protocol-body"
		e.AuthUser = username
		e.AuthResult = map[string]string{"0": "no-credentials", "1": "success", "-1": "failed"}[authState]

		if authState != "1" {
			msg := "Login Required"
			if authState == "-1" {
				msg = "Login Failed"
			}
			unauthLib := DeoLibrary{
				Authorized: authState,
				Scenes: []DeoListScenes{
					{
						Name: msg,
						List: nil,
					},
				},
			}
			resp.WriteHeaderAndEntity(http.StatusOK, unauthLib)
			return
		}
	} else {
		e.Note("player auth disabled, allowing request")
	}
	setPlayerSessionCookie(ctx, e, resp)
	chain.ProcessFilter(req, resp)
}

type DeoVRResource struct{}

func (i DeoVRResource) WebService() *restful.WebService {
	tags := []string{"DeoVR"}

	ws := new(restful.WebService)

	ws.Path("/deovr").
		Consumes(restful.MIME_JSON, "application/x-www-form-urlencoded").
		Produces(restful.MIME_JSON)

	ws.Route(ws.HEAD("/").To(i.getDeoLibrary))

	ws.Route(ws.GET("/").Filter(restfulAuthFilter).To(i.getDeoLibrary).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoLibrary{}))
	ws.Route(ws.POST("/").Filter(restfulAuthFilter).To(i.getDeoLibrary).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoLibrary{}))

	ws.Route(ws.GET("/{scene-id}").Filter(restfulAuthFilter).To(i.getDeoScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))
	ws.Route(ws.POST("/{scene-id}").Filter(restfulAuthFilter).To(i.getDeoScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))

	ws.Route(ws.GET("/file/{file-id}").Filter(restfulAuthFilter).To(i.getDeoFile).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))
	ws.Route(ws.POST("file/{file-id}").Filter(restfulAuthFilter).To(i.getDeoFile).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))

	return ws
}

// DeoVRDeeplinkResource serves the per-scene single-video deeplink JSON at
// /api/deovr/<scene-id>.json. The .json suffix is required: DeoVR expects an
// explicit JSON link when following a deovr:// deeplink from a scene page.
// Auth is handled by apiAuthFilter, which accepts the per-scene ?token= on
// /api/deovr/ paths in addition to the normal Basic/cookie credentials.
type DeoVRDeeplinkResource struct{}

func (i DeoVRDeeplinkResource) WebService() *restful.WebService {
	tags := []string{"DeoVR"}

	ws := new(restful.WebService)

	ws.Path("/api/deovr").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("/{scene-file}").To(i.getSceneDeeplink).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))

	return ws
}

func (i DeoVRDeeplinkResource) getSceneDeeplink(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DeoVRDeeplinkResource.getSceneDeeplink")
	defer span.End()
	if !config.Config.Interfaces.DeoVR.Enabled {
		resp.WriteErrorString(http.StatusNotFound, "DeoVR interface is disabled")
		return
	}

	sceneFile := req.PathParameter("scene-file")
	if !strings.HasSuffix(sceneFile, ".json") {
		resp.WriteErrorString(http.StatusNotFound, "deeplink URLs must end in .json")
		return
	}
	sceneID := strings.TrimSuffix(sceneFile, ".json")

	// Deep links are followed from the public address of the instance; the
	// configured public URL wins over the request host so the media URLs in
	// the payload stay correct even when a reverse proxy does not forward
	// Host / X-Forwarded-Proto.
	baseURL := config.Config.Server.PublicURL
	if baseURL == "" {
		baseURL = getProto(ctx, req) + "://" + req.Request.Host
	}

	payload, err := buildDeoScenePayload(ctx, sceneID, baseURL)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		resp.WriteErrorString(http.StatusNotFound, "scene not found")
		return
	}

	resp.WriteHeaderAndEntity(http.StatusOK, payload)
}

func (i DeoVRResource) getDeoFile(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DeoVRResource.getDeoFile")
	defer span.End()
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	setDeoPlayerHost(ctx, req)

	dnt := ""
	if config.Config.Interfaces.DeoVR.RemoteEnabled || !config.Config.Interfaces.DeoVR.TrackWatchTime {
		dnt = "?dnt=true"
	}

	db, _ := models.GetDB(ctx)

	fileId, err := strconv.Atoi(req.PathParameter("file-id"))
	if err != nil {
		return
	}

	var file models.File
	file, _ = gorm.G[models.File](db).Where("id = ?", uint(fileId)).First(ctx)

	height := file.VideoHeight
	width := file.VideoWidth
	var sources []DeoSceneEncoding
	sources = append(sources, DeoSceneEncoding{
		Name: fmt.Sprintf("File 1/1 - %v", humanize.Bytes(uint64(file.Size))),
		VideoSources: []DeoSceneVideoSource{
			{
				Resolution: height,
				Height:     height,
				Width:      width,
				Size:       file.Size,
				URL:        fmt.Sprintf("%v/api/dms/file/%v%v", session.DeoRequestHost, file.ID, dnt),
			},
		},
	})

	deoScene := DeoScene{
		ID:          999900000 + file.ID,
		Authorized:  1,
		Description: file.Filename,
		Title:       file.Filename,
		Date:        file.CreatedTime.Unix(),
		IsFavorite:  false,
		Is3D:        true,
		Encodings:   sources,
		VideoLength: int(file.VideoDuration),
	}

	resp.WriteHeaderAndEntity(http.StatusOK, deoScene)
}

func (i DeoVRResource) getDeoScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DeoVRResource.getDeoScene")
	defer span.End()
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	sceneID := req.PathParameter("scene-id")
	if sceneID == "" {
		return
	}

	setDeoPlayerHost(ctx, req)

	payload, err := buildDeoScenePayload(ctx, sceneID, session.DeoRequestHost)
	if err != nil {
		slog.ErrorContext(ctx, "Error", "error", err)
		return
	}

	resp.WriteHeaderAndEntity(http.StatusOK, payload)
}

// buildDeoScenePayload assembles the DeoVR single-video deeplink JSON for a
// scene (a DeoScene, or DeoScenePassthrough when chroma-key data applies).
// baseURL is the absolute origin for every media URL in the payload — the
// player endpoint passes session.DeoRequestHost, the deeplink endpoint the
// configured public URL (falling back to the request host). The helper
// deliberately does not touch session globals.
func buildDeoScenePayload(ctx context.Context, sceneID string, baseURL string) (ret1 interface{}, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "api.buildDeoScenePayload")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	dnt := ""
	if config.Config.Interfaces.DeoVR.RemoteEnabled || !config.Config.Interfaces.DeoVR.TrackWatchTime {
		dnt = "?dnt=true"
	}

	db, _ := models.GetDB(ctx)

	var scene models.Scene
	err := db.Preload("Cast").
		Preload("Tags").
		Preload("Cuepoints", "track is null").
		Where("id = ?", sceneID).First(&scene).Error
	if err != nil {
		return nil, err
	}
	if len(scene.Cuepoints) == 0 {
		db.Preload("Cast").
			Preload("Tags").
			Preload("Cuepoints", "track = 0").
			Preload("Files").
			Where("id = ?", sceneID).First(&scene)
	}

	var stereoMode string = ""
	var screenType string = ""

	var actors []DeoSceneActor
	for i := range scene.Cast {
		actors = append(actors, DeoSceneActor{
			ID:   scene.Cast[i].ID,
			Name: scene.Cast[i].Name,
		})
	}

	var categories []DeoSceneCategory
	for i := range scene.Tags {
		categories = append(categories, DeoSceneCategory{
			Tag: DeoSceneTag{
				ID:   scene.Tags[i].ID,
				Name: scene.Tags[i].Name,
			},
		})
	}

	var videoLength float64

	var sources []DeoSceneEncoding
	var sourcesSpatial []DeoSceneEncoding
	var videoFiles []models.File
	videoFiles, err = scene.GetVideoFilesSorted(ctx, config.Config.Interfaces.Players.VideoSortSeq)
	if err != nil {
		return nil, err
	}

	var sceneMultiProjection bool = true

	for i, file := range videoFiles {
		height := file.VideoHeight
		width := file.VideoWidth
		source := DeoSceneEncoding{
			Name: fmt.Sprintf("File %v/%v %vp - %v", i+1, len(videoFiles), file.VideoHeight, humanize.Bytes(uint64(file.Size))),
			VideoSources: []DeoSceneVideoSource{
				{
					Resolution: height,
					Height:     height,
					Width:      width,
					Size:       file.Size,
					URL:        fmt.Sprintf("%v/api/dms/file/%v/%v%v", baseURL, file.ID, scene.GetFunscriptTitle(ctx), dnt),
				},
			},
		}

		sources = append(sources, source)
		if strings.Contains(strings.ToLower(file.Filename), "fb360") {
			sourcesSpatial = append(sourcesSpatial, source)
		}

		videoLength = file.VideoDuration

		// Test scene w/multiple videos for different projection types
		if (i > 0) && (file.VideoProjection != videoFiles[i-1].VideoProjection) {
			sceneMultiProjection = false
		}
	}

	var deoScriptFiles []DeoSceneScriptFile
	var scriptFiles []models.File
	scriptFiles, err = scene.GetScriptFilesSorted(ctx, config.Config.Interfaces.Players.ScriptSortSeq)
	if err != nil {
		return nil, err
	}

	for _, file := range scriptFiles {
		if strings.HasSuffix(file.Filename, ".funscript") {
			deoScriptFiles = append(deoScriptFiles, DeoSceneScriptFile{
				Title: file.Filename,
				URL:   fmt.Sprintf("%v/api/dms/file/%v", baseURL, file.ID),
			})
		}
	}

	var deoHSPFiles []DeoSceneHSPFile
	var hspFiles []models.File
	hspFiles, err = scene.GetHSPFiles(ctx)
	if err != nil {
		return nil, err
	}

	for _, file := range hspFiles {
		deoHSPFiles = append(deoHSPFiles, DeoSceneHSPFile{
			Title: file.Filename,
			URL:   fmt.Sprintf("%v/api/dms/file/%v", baseURL, file.ID),
		})
	}

	var cuepoints []DeoSceneTimestamp
	for i := range scene.Cuepoints {
		cuepoints = append(cuepoints, DeoSceneTimestamp{
			TS:   uint(scene.Cuepoints[i].TimeStart),
			Name: scene.Cuepoints[i].Name,
		})
	}
	sort.Slice(cuepoints, func(i, j int) bool {
		return cuepoints[i].TS < cuepoints[j].TS
	})

	var hasAlpha bool = false

	// Set Scene projection IF either single video or all videos have same projection type
	if sceneMultiProjection && len(videoFiles) > 0 {
		if videoFiles[0].VideoProjection == "mkx200" ||
			videoFiles[0].VideoProjection == "mkx220" ||
			videoFiles[0].VideoProjection == "rf52" ||
			videoFiles[0].VideoProjection == "fisheye190" ||
			videoFiles[0].VideoProjection == "fisheye" ||
			videoFiles[0].VideoProjection == "vrca220" {
			stereoMode = "sbs"
			screenType = videoFiles[0].VideoProjection
		}

		if videoFiles[0].VideoProjection == "180_sbs" {
			stereoMode = "sbs"
			screenType = "dome"
		}

		if videoFiles[0].VideoProjection == "360_tb" {
			stereoMode = "tb"
			screenType = "sphere"
		}

		if videoFiles[0].VideoProjection == "flat" {
			stereoMode = "off"
			screenType = "flat"
		}

		if videoFiles[0].VideoProjection == "360_mono" {
			stereoMode = "off"
			screenType = "sphere"
		}

		if videoFiles[0].VideoProjection == "180_mono" {
			stereoMode = "off"
			screenType = "dome"
		}

		hasAlpha = videoFiles[0].HasAlpha
	}

	title := scene.Title

	// Passthrough
	var ckdata map[string]interface{}
	//	nochromaKey := `{"enabled":false,"hasAlpha":false,"h":0,"opacity":0,"s":0,"threshold":0,"v":0}`
	chromaKey := gjson.Parse(scene.ChromaKey)
	_ = chromaKey
	if gjson.Valid(scene.ChromaKey) {
		if err := json.Unmarshal([]byte(scene.ChromaKey), &ckdata); err != nil {
			slog.ErrorContext(ctx, "Error", "error", err)
		}
		result := gjson.Get(scene.ChromaKey, "hasAlpha")
		if !result.Exists() || ckdata["hasAlpha"] == "" {
			//			if ckdata["."].(map[string]interface{})["hasAlpha"] = "false" || ckdata["."].(map[string]interface{})["hasAlpha"] = "" {

			// setting hasAlpha to false
			ckdata["hasAlpha"] = "false"
		}
		// Convert back to JSON string
		ckup, err := json.Marshal(ckdata)
		if err != nil {
			slog.ErrorContext(ctx, "Error", "error", err)
		}
		chromaKey = gjson.ParseBytes(ckup)
	} else if hasAlpha {
		chromaKey = gjson.Parse(`{"enabled":true,"hasAlpha":true,"h":0,"opacity":0,"s":0,"threshold":0,"v":0}`)
	}

	// set date to EPOCH in case it is missing or 0001-01-01
	finalDate := scene.ReleaseDate.Unix()
	if finalDate < 0 {
		finalDate = 0
	}

	deoScene := DeoScene{
		ID:               scene.ID,
		Authorized:       1,
		Title:            title,
		Description:      scene.Synopsis,
		Date:             finalDate,
		Actors:           actors,
		Paysite:          DeoScenePaysite{ID: 1, Name: scene.Site, Is3rdParty: true},
		IsFavorite:       scene.Favourite,
		IsScripted:       scene.IsScripted,
		IsWatchlist:      scene.Watchlist,
		RatingAvg:        scene.StarRating,
		FullVideoReady:   true,
		FullAccess:       true,
		ThumbnailURL:     scene.CoverURL,
		StereoMode:       stereoMode,
		Is3D:             true,
		ScreenType:       screenType,
		Encodings:        sources,
		EncodingsSpatial: sourcesSpatial,
		VideoLength:      int(videoLength),
		Timestamps:       cuepoints,
		Categories:       categories,
		Fleshlight:       deoScriptFiles,
		HSProfile:        deoHSPFiles,
	}

	if scene.HasVideoPreview {
		deoScene.VideoPreview = fmt.Sprintf("%v/api/dms/preview/%v", baseURL, scene.SceneID)
	}

	if gjson.Valid(scene.ChromaKey) || hasAlpha {
		deoPtScene := DeoScenePassthrough{
			ID:               scene.ID,
			Authorized:       1,
			Title:            title,
			Description:      scene.Synopsis,
			Date:             finalDate,
			Actors:           actors,
			Paysite:          DeoScenePaysite{ID: 1, Name: scene.Site, Is3rdParty: true},
			IsFavorite:       scene.Favourite,
			IsScripted:       scene.IsScripted,
			IsWatchlist:      scene.Watchlist,
			RatingAvg:        scene.StarRating,
			FullVideoReady:   true,
			FullAccess:       true,
			ThumbnailURL:     scene.CoverURL,
			StereoMode:       stereoMode,
			Is3D:             true,
			ScreenType:       screenType,
			Encodings:        sources,
			EncodingsSpatial: sourcesSpatial,
			VideoLength:      int(videoLength),
			Timestamps:       cuepoints,
			Categories:       categories,
			Fleshlight:       deoScriptFiles,
			HSProfile:        deoHSPFiles,
			ChromaKey: DeoSceneChromaKey{
				Enabled:   chromaKey.Get("enabled").String(),
				HasAlpha:  chromaKey.Get("hasAlpha").String(),
				H:         chromaKey.Get("h").Float(),
				Opacity:   chromaKey.Get("opacity").Float(),
				S:         chromaKey.Get("s").Float(),
				Threshold: chromaKey.Get("threshold").Float(),
				V:         chromaKey.Get("v").Float(),
			},
			VideoPreview: deoScene.VideoPreview,
		}
		return &deoPtScene, nil
	}

	return &deoScene, nil
}

func (i DeoVRResource) getDeoLibrary(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DeoVRResource.getDeoLibrary")
	defer span.End()
	slog.InfoContext(ctx, "getDeoLibrary called", "enabled", config.Config.Interfaces.DeoVR.Enabled)
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	setDeoPlayerHost(ctx, req)

	db, _ := models.GetDB(ctx)

	var sceneLists []DeoListScenes

	var savedPlaylists []models.Playlist
	savedPlaylists, _ = gorm.G[models.Playlist](db).Where("is_deo_enabled = ?", true).Order("ordering asc").Find(ctx)

	for i := range savedPlaylists {
		var r models.RequestSceneList

		if err := json.Unmarshal([]byte(savedPlaylists[i].SearchParams), &r); err == nil {
			r.IsAccessible = optional.NewBool(true)
			r.IsAvailable = optional.NewBool(true)

			summaries := models.QuerySceneSummaries(ctx, r)
			sceneLists = append(sceneLists, DeoListScenes{
				Name: savedPlaylists[i].Name,
				List: scenesToDeoList(ctx, req, summaries),
			})
		}
	}

	// Add unmatched files at the end
	var unmatched []models.File
	db.Model(&unmatched).
		Preload("Volume").
		Where("files.scene_id = 0").
		Where("files.type = 'video'").
		Order("created_time desc").
		Find(&unmatched)

	sceneLists = append(sceneLists, DeoListScenes{
		Name: "Unmatched",
		List: filesToDeoList(ctx, req, unmatched),
	})

	resp.WriteHeaderAndEntity(http.StatusOK, DeoLibrary{
		Authorized: "1",
		Scenes:     sceneLists,
	})
}

func scenesToDeoList(ctx context.Context, req *restful.Request, scenes []models.SceneSummary) []DeoListItem {
	ctx, span := XBVRTrace.Start(ctx, "api.scenesToDeoList")
	defer span.End()
	setDeoPlayerHost(ctx, req)

	list := make([]DeoListItem, 0)
	for i := range scenes {
		item := DeoListItem{
			Title:        scenes[i].Title,
			VideoLength:  scenes[i].Duration * 60,
			ThumbnailURL: scenes[i].CoverURL,
			VideoURL:     fmt.Sprintf("%v/deovr/%v", session.DeoRequestHost, scenes[i].ID),
		}
		list = append(list, item)
	}
	return list
}

func filesToDeoList(ctx context.Context, req *restful.Request, files []models.File) []DeoListItem {
	ctx, span := XBVRTrace.Start(ctx, "api.filesToDeoList")
	defer span.End()
	setDeoPlayerHost(ctx, req)

	dnt := ""
	if config.Config.Interfaces.DeoVR.RemoteEnabled || !config.Config.Interfaces.DeoVR.TrackWatchTime {
		dnt = "?dnt=true"
	}

	list := make([]DeoListItem, 0)
	for i := range files {
		if files[i].Volume.Type == "local" {
			if !files[i].Volume.IsAvailable {
				continue
			}
		}
		item := DeoListItem{
			Title:       files[i].Filename,
			VideoLength: uint(files[i].VideoDuration),
			VideoURL:    fmt.Sprintf("%v/deovr/file/%v%v", session.DeoRequestHost, files[i].ID, dnt),
		}
		list = append(list, item)
	}
	return list
}
