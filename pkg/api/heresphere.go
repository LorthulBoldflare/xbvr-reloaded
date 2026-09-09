package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/dustin/go-humanize"
	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	"github.com/markphelps/optional"
	"github.com/tidwall/gjson"
	. "github.com/xbapps/xbvr/pkg/otel"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/xbapps/xbvr/pkg/authlog"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/scrape"
	"github.com/xbapps/xbvr/pkg/tasks"
	"gorm.io/gorm"
)

type HeresphereLibrary struct {
	Access  int                    `json:"access"`
	Library []HeresphereListScenes `json:"library"`
}

type HeresphereListScenes struct {
	Name string   `json:"name"`
	List []string `json:"list"`
}

type HeresphereVideo struct {
	Access               int                            `json:"access"`
	Title                string                         `json:"title"`
	Description          string                         `json:"description"`
	ThumbnailImage       string                         `json:"thumbnailImage"`
	ThumbnailVideo       string                         `json:"thumbnailVideo,omitempty"`
	DateReleased         string                         `json:"dateReleased"`
	DateAdded            string                         `json:"dateAdded"`
	DurationMilliseconds uint                           `json:"duration"`
	Rating               float64                        `json:"rating,omitempty"`
	IsFavorite           bool                           `json:"isFavorite"`
	Projection           string                         `json:"projection"`
	Stereo               string                         `json:"stereo"`
	FOV                  float64                        `json:"fov"`
	Lens                 string                         `json:"lens"`
	HspUrl               string                         `json:"hsp,omitempty"`
	Scripts              []HeresphereScript             `json:"scripts,omitempty"`
	Subtitles            []HeresphereSubtitles          `json:"subtitles,omitempty"`
	Tags                 []HeresphereTag                `json:"tags,omitempty"`
	Media                []HeresphereMedia              `json:"media"`
	AlphaPackedSettings  *HereSphereAlphaPackedSettings `json:"alphaPackedSettings,omitempty"`
	WriteFavorite        bool                           `json:"writeFavorite"`
	WriteRating          bool                           `json:"writeRating"`
	WriteTags            bool                           `json:"writeTags"`
	WriteHSP             bool                           `json:"writeHSP"`
}

type HeresphereScript struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type HeresphereSubtitles struct {
	Name     string `json:"name"`
	Language string `json:"language"`
	URL      string `json:"url"`
}

type HeresphereTag struct {
	Name              string  `json:"name"`
	StartMilliseconds float64 `json:"start,omitempty"`
	EndMilliseconds   float64 `json:"end,omitempty"`
	Track             *int    `json:"track,omitempty"`
	Rating            float64 `json:"rating,omitempty"`
}

type HeresphereMedia struct {
	Name    string             `json:"name"`
	Sources []HeresphereSource `json:"sources"`
}

type StringOrInt string
type HeresphereSource struct {
	Resolution StringOrInt `json:"resolution"`
	Height     int         `json:"height"`
	Width      int         `json:"width"`
	Size       int64       `json:"size"`
	URL        string      `json:"url"`
}

type HereSphereAlphaPackedSettings struct {
	DefaultSettings bool `json:"defaultSettings"` // not an actual setting, the struct does not get marshalled if it is empty
}

type HereSphereAuthRequest struct {
	Username         string           `json:"username"`
	Password         string           `json:"password"`
	Rating           *float64         `json:"rating"`
	IsFavorite       *bool            `json:"isFavorite"`
	Hsp              *string          `json:"hsp"`
	Tags             *[]HeresphereTag `json:"tags"`
	DeleteFiles      *bool            `json:"deleteFile"`
	NeedsMediaSource optional.Bool    `json:"needsMediaSource"`
}

// heresphereRequestBodyKey stores the raw request body on the request
// context. The body must be buffered by the auth filter (reading it consumes
// the stream) and shared with the handler without a package-level global,
// which raced on concurrent requests.
type heresphereRequestBodyKeyT struct{}

var heresphereRequestBodyKey heresphereRequestBodyKeyT

func getHeresphereRequestBody(ctx context.Context, req *restful.Request) []byte {
	ctx, span := XBVRTrace.Start(ctx, "api.getHeresphereRequestBody")
	defer span.End()
	if body, ok := ctx.Value(heresphereRequestBodyKey).([]byte); ok {
		return body
	}
	return nil
}

func HeresphereAuthFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.HeresphereAuthFilter")
	defer span.End()
	requestBody, _ := io.ReadAll(req.Request.Body)
	req.Request = req.Request.WithContext(context.WithValue(req.Request.Context(), heresphereRequestBodyKey, requestBody))
	e := authlog.Start(ctx, "heresphere", req.Request, requestBody)
	defer e.Done()

	if isDeoAuthEnabled(ctx) {
		authState := 0
		var requestData HereSphereAuthRequest

		if err := json.Unmarshal(requestBody, &requestData); err == nil {
			if requestData.Username != "" && requestData.Password != "" {
				cmpErr := bcrypt.CompareHashAndPassword([]byte(config.Config.Interfaces.DeoVR.Password), []byte(requestData.Password))
				if requestData.Username == config.Config.Interfaces.DeoVR.Username && cmpErr == nil {
					authState = 1
				} else {
					authState = -1
				}
			}
		}

		e.AuthMethod = "protocol-body"
		e.AuthUser = requestData.Username
		e.AuthResult = map[int]string{0: "no-credentials", 1: "success", -1: "failed"}[authState]

		if authState != 1 {
			msg := "Login Required"
			if authState == -1 {
				msg = "Login Failed"
			}
			unauthLib := HeresphereLibrary{
				Access: authState,
				Library: []HeresphereListScenes{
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

func HeresphereResponseFilter(req *restful.Request, resp *restful.Response, chain *restful.FilterChain) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.HeresphereResponseFilter")
	defer span.End()
	resp.AddHeader("HereSphere-JSON-Version", "1")
	chain.ProcessFilter(req, resp)
}

type HeresphereResource struct{}

func (i HeresphereResource) WebService() *restful.WebService {
	tags := []string{"HereSphere"}

	ws := new(restful.WebService)

	ws.Path("/heresphere").
		Filter(HeresphereResponseFilter).
		Consumes(restful.MIME_JSON, "application/x-www-form-urlencoded").
		Produces(restful.MIME_JSON)

	ws.Route(ws.HEAD("/").To(i.getHeresphereLibrary))

	ws.Route(ws.GET("/").Filter(HeresphereAuthFilter).To(i.getHeresphereLibrary).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoLibrary{}))
	ws.Route(ws.POST("/").Filter(HeresphereAuthFilter).To(i.getHeresphereLibrary).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoLibrary{}))

	ws.Route(ws.GET("/{scene-id}").Filter(HeresphereAuthFilter).To(i.getHeresphereScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))
	ws.Route(ws.POST("/{scene-id}").Filter(HeresphereAuthFilter).To(i.getHeresphereScene).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))

	ws.Route(ws.GET("/file/{file-id}").Filter(HeresphereAuthFilter).To(i.getHeresphereFile).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))
	ws.Route(ws.POST("file/{file-id}").Filter(HeresphereAuthFilter).To(i.getHeresphereFile).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(DeoScene{}))
	return ws
}

func (i HeresphereResource) getHeresphereFile(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.HeresphereResource.getHeresphereFile")
	defer span.End()
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	var requestData HereSphereAuthRequest
	if err := json.Unmarshal(getHeresphereRequestBody(ctx, req), &requestData); err != nil {
		slog.WarnContext(ctx, "Error decoding heresphere api POST request", "error", err, "uri", req.Request.RequestURI)
	}

	dnt := ""
	if !config.Config.Interfaces.DeoVR.TrackWatchTime {
		dnt = "?dnt=true"
	}

	db, _ := models.GetDB(ctx)

	fileId, err := strconv.Atoi(req.PathParameter("file-id"))
	if err != nil {
		return
	}

	var file models.File
	file, _ = gorm.G[models.File](db).Where("id = ?", uint(fileId)).First(ctx)

	resolution := strconv.Itoa(file.VideoHeight)
	height := file.VideoHeight
	width := file.VideoWidth
	if file.VideoProjection == "360_tb" {
		resolution = strconv.Itoa(file.VideoHeight / 2)
	}

	var media []HeresphereMedia
	media = append(media, HeresphereMedia{
		Name: fmt.Sprintf("File 1/1 %vp - %v", resolution, humanize.Bytes(uint64(file.Size))),
		Sources: []HeresphereSource{
			{
				Resolution: StringOrInt(resolution),
				Height:     height,
				Width:      width,
				Size:       file.Size,
				URL:        fmt.Sprintf("%v://%v/api/dms/file/%v%v", getProto(ctx, req), req.Request.Host, file.ID, dnt),
			},
		},
	})

	video := HeresphereVideo{
		Access:               1,
		Title:                file.Filename,
		Description:          file.Filename,
		ThumbnailImage:       getProto(ctx, req) + "://" + req.Request.Host + "/ui/images/blank.png",
		DateReleased:         file.CreatedTime.Format("2006-01-02"),
		DateAdded:            file.CreatedTime.Format("2006-01-02"),
		DurationMilliseconds: uint(file.VideoDuration * 1000),
		Media:                media,
	}
	if requestData.DeleteFiles != nil && config.Config.Interfaces.Heresphere.AllowFileDeletes {
		slog.InfoContext(ctx, "Got request by HereSphere to delete file", "filename", file.Filename)
		removeFileByFileId(ctx, file.ID)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, video)
}

func (i HeresphereResource) getHeresphereScene(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.HeresphereResource.getHeresphereScene")
	defer span.End()
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	var requestData HereSphereAuthRequest

	if err := json.Unmarshal(getHeresphereRequestBody(ctx, req), &requestData); err != nil {
		slog.WarnContext(ctx, "Error decoding heresphere api POST request", "error", err, "uri", req.Request.RequestURI)
	}

	sceneID := req.PathParameter("scene-id")
	if sceneID == "" {
		return
	}

	dnt := ""
	if !config.Config.Interfaces.DeoVR.TrackWatchTime {
		dnt = "?dnt=true"
	}

	db, _ := models.GetDB(ctx)

	var scene models.Scene
	err := db.Preload("Cast").
		Preload("Tags").
		Preload("Cuepoints", "track is not null").
		Preload("Files").
		Where("id = ?", sceneID).First(&scene).Error
	if err != nil {
		slog.ErrorContext(ctx, "Failed to load scene", "error", err)
		return
	}
	if len(scene.Cuepoints) == 0 {
		db.Preload("Cast").
			Preload("Tags").
			Preload("Cuepoints", "track is null").
			Preload("Files").
			Where("id = ?", sceneID).First(&scene)
	}

	var videoFiles []models.File
	videoFiles, err = scene.GetVideoFilesSorted(ctx, config.Config.Interfaces.Players.VideoSortSeq)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get sorted video files", "error", err)
		return
	}

	if len(videoFiles) == 0 {
		ProcessHeresphereUpdates(ctx, &scene, requestData, models.File{})
	} else {
		ProcessHeresphereUpdates(ctx, &scene, requestData, videoFiles[0])
	}

	features := make(map[string]bool, 30)
	addFeatureTag := func(feature string) {
		if !features[feature] {
			features[feature] = true
		}
	}

	var media []HeresphereMedia

	videoLength := float64(scene.Duration)

	for i, file := range videoFiles {
		height := file.VideoHeight
		width := file.VideoWidth
		resolution := strconv.Itoa(file.VideoHeight)
		vertresolution := file.VideoWidth

		if file.VideoProjection == "360_tb" {
			resolution = strconv.Itoa(file.VideoHeight / 2)
			vertresolution = vertresolution * 2
		}

		resolutionClass := fmt.Sprintf("%0.fK", math.Round(float64(vertresolution)/1000))
		addFeatureTag("Resolution: " + resolutionClass)

		if file.VideoAvgFrameRateVal > 1.0 {
			addFeatureTag(fmt.Sprintf("Frame Rate: %.0ffps", file.VideoAvgFrameRateVal))
		}

		mediafile := HeresphereMedia{
			Name: fmt.Sprintf("File %v/%v %vp - %v", i+1, len(videoFiles), resolution, humanize.Bytes(uint64(file.Size))),
			Sources: []HeresphereSource{
				{
					Resolution: StringOrInt(resolution),
					Height:     height,
					Width:      width,
					Size:       file.Size,
					URL:        fmt.Sprintf("%v://%v/api/dms/file/%v%v", getProto(ctx, req), req.Request.Host, file.ID, dnt),
				},
			},
		}

		media = append(media, mediafile)
		videoLength = file.VideoDuration
	}

	if len(videoFiles) == 0 && config.Config.Web.SceneTrailerlist && requestData.NeedsMediaSource.OrElse(true) {
		switch scene.TrailerType {
		case "heresphere":
			heresphereScene := LoadHeresphereScene(ctx, scene.TrailerSource)
			media = append(media, heresphereScene.Media...)
		case "slr", "deovr":
			deovrScene := LoadDeovrScene(ctx, scene.TrailerSource)
			var hsp HeresphereMedia
			for _, encoding := range deovrScene.Encodings {
				if len(encoding.VideoSources) > 0 {
					hsp.Name = encoding.Name
					for _, source := range encoding.VideoSources {
						hspSource := HeresphereSource(HeresphereSource{Resolution: StringOrInt(strconv.Itoa(source.Resolution)), Height: source.Height, Width: source.Width, Size: source.Size, URL: source.URL})
						hsp.Sources = append(hsp.Sources, hspSource)
					}
					media = append(media, hsp)
				}
			}

		case "url":
			sources := LoadUrl(ctx, scene.TrailerSource)
			media = copyVideoSourceResponse(ctx, sources, media)
		case "urls":
			sources := models.VideoSourceResponse{}
			if err := json.Unmarshal([]byte(scene.TrailerSource), &sources); err == nil {
				media = copyVideoSourceResponse(ctx, sources, media)
			}
		case "scrape_html":
			sources := ScrapeHtml(ctx, scene.TrailerSource)
			media = copyVideoSourceResponse(ctx, sources, media)
		case "scrape_json":
			sources := ScrapeJson(ctx, scene.TrailerSource)
			media = copyVideoSourceResponse(ctx, sources, media)
		case "load_json":
			sources := LoadJson(ctx, scene.TrailerSource)
			media = copyVideoSourceResponse(ctx, sources, media)
		case "vrporn":
			sources := scrape.VRPornTrailer(ctx, scene.TrailerSource)
			media = copyVideoSourceResponse(ctx, sources, media)
		}
	}

	if len(videoFiles) > 1 {
		addFeatureTag("Multiple video files")
	}

	var tags []HeresphereTag

	cuepoints := scene.Cuepoints
	sort.Slice(cuepoints, func(i, j int) bool {
		return cuepoints[i].TimeStart < cuepoints[j].TimeStart
	})

	if len(scene.Cuepoints) > 0 {
		if scene.Cuepoints[0].Track == nil {
			// basic cuepoint data
			end := 0
			var trackAssignments []string
			for i := range cuepoints {
				start := int(cuepoints[i].TimeStart * 1000)
				if i+1 < len(cuepoints) {
					end = int(cuepoints[i+1].TimeStart*1000) - 1
				} else if int(videoLength*1000) > start {
					end = int(videoLength * 1000)
				} else {
					end = start + 1000
				}

				if !config.Config.Interfaces.Heresphere.MultitrackCuepoints && !config.Config.Interfaces.Heresphere.MultitrackCastCuepoints {
					track := 0
					tags = append(tags, HeresphereTag{
						Name:              scene.Cuepoints[i].Name,
						StartMilliseconds: float64(start),
						EndMilliseconds:   float64(end),
						Track:             &track,
					})
				} else {
					// determine cast ve non-cast cuepoints
					var cast []string
					var cuepoints []string
					for _, cuepointName := range strings.Split(scene.Cuepoints[i].Name, "-") {
						if isCast(ctx, cuepointName, scene) {
							cast = append(cast, cuepointName)
						} else {
							cuepoints = append(cuepoints, cuepointName)
						}
					}

					if config.Config.Interfaces.Heresphere.MultitrackCuepoints {
						for idx, cuepoint := range cuepoints {
							track, _ := findTrack(ctx, idx, len(cuepoints), cuepoint, &trackAssignments, scene)
							if track == 0 && !config.Config.Interfaces.Heresphere.MultitrackCastCuepoints && len(cast) > 0 {
								cuepoint = strings.Join(cast, "-") + "-" + cuepoint
							}
							tags = append(tags, HeresphereTag{
								Name:              cuepoint,
								StartMilliseconds: float64(start),
								EndMilliseconds:   float64(end),
								Track:             &track,
							})
						}
					} else {
						track := 0
						tags = append(tags, HeresphereTag{
							Name:              strings.Join(cuepoints, "-"),
							StartMilliseconds: float64(start),
							EndMilliseconds:   float64(end),
							Track:             &track,
						})
					}
					if len(cast) > 0 {
						if config.Config.Interfaces.Heresphere.MultitrackCastCuepoints {
							for _, actor := range cast {
								track, _ := findTrack(ctx, 0, 0, actor, &trackAssignments, scene)
								tags = append(tags, HeresphereTag{
									Name:              actor,
									StartMilliseconds: float64(start),
									EndMilliseconds:   float64(end),
									Track:             &track,
								})
							}
						} else {
							if len(cuepoints) == 0 {
								track := 0
								tags = append(tags, HeresphereTag{
									Name:              strings.Join(cast, "-"),
									StartMilliseconds: float64(start),
									EndMilliseconds:   float64(end),
									Track:             &track,
								})
							}
						}
					}
				}
			}
		} else {
			// extra heresphere cuepoint attributes
			for _, cuepoint := range cuepoints {
				trackNo := int(*cuepoint.Track)
				tags = append(tags, HeresphereTag{
					Name:              cuepoint.Name,
					StartMilliseconds: cuepoint.TimeStart * 1000,
					EndMilliseconds:   cuepoint.TimeEnd * 1000,
					Track:             &trackNo,
					Rating:            cuepoint.Rating,
				})

			}
		}
		addFeatureTag("Has cuepoints")
	}

	if scene.IsHidden {
		addFeatureTag("Hidden")
	}

	tags = append(tags, HeresphereTag{
		Name: "Studio:" + scene.Site,
	})

	akaCnt := 0
	for i := range scene.Cast {
		if strings.HasPrefix(scene.Cast[i].Name, "aka:") {
			akaCnt++
			tags = append(tags, HeresphereTag{
				Name: strings.Replace(scene.Cast[i].Name, ",", "/", -1),
			})
		} else {
			tags = append(tags, HeresphereTag{
				Name: "Talent:" + scene.Cast[i].Name,
			})
		}
		if scene.Cast[i].CupSize != "" {
			addFeatureTag("Actor Cup Size " + scene.Cast[i].CupSize)
		}
	}
	if (len(scene.Cast) - akaCnt) > 5 {
		addFeatureTag("Cast: 6+")
	} else if (len(scene.Cast) - akaCnt) > 0 {
		addFeatureTag(fmt.Sprintf("Cast: %d", (len(scene.Cast) - akaCnt)))
	}

	for i := range scene.Tags {
		if strings.HasPrefix(scene.Tags[i].Name, "tag group:") {
			akaCnt++
			tags = append(tags, HeresphereTag{
				Name: strings.Replace(strings.Replace(scene.Tags[i].Name, ",", "/", -1), "tag group:", "Tag Group:", 1),
			})
		} else {
			tags = append(tags, HeresphereTag{
				Name: "Category:" + scene.Tags[i].Name,
			})
		}
	}

	var heresphereScriptFiles []HeresphereScript
	var scriptFiles []models.File
	scriptFiles, err = scene.GetScriptFilesSorted(ctx, config.Config.Interfaces.Players.ScriptSortSeq)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get sorted script files", "error", err)
		return
	}

	for _, file := range scriptFiles {
		addFeatureTag("Is scripted")
		heresphereScriptFiles = append(heresphereScriptFiles, HeresphereScript{
			Name: file.Filename,
			URL:  fmt.Sprintf("%v://%v/api/dms/file/%v", getProto(ctx, req), req.Request.Host, file.ID),
		})

		if scene.HumanScript {
			addFeatureTag("Hand Crafted Funscript")
		}
		if scene.AiScript {
			addFeatureTag("AI Generated Funscript")
		}
	}

	var heresphereSubtitlesFiles []HeresphereSubtitles
	var subtitlesFiles []models.File
	subtitlesFiles, err = scene.GetSubtitlesFilesSorted(ctx, config.Config.Interfaces.Players.SubtitleSortSeq)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get sorted subtitles files", "error", err)
		return
	}

	getLanguage := func(path string) string {
		path = path[:len(path)-4]
		index := strings.LastIndex(path, ".")
		if index > -1 {
			languageCode := path[index+1:]
			languageTag, err := language.Parse(languageCode)
			if err != nil {
				slog.ErrorContext(ctx, "Failed to parse language", "error", err)
				languageTag = language.MustParse("en")
			}
			en := display.English.Languages()
			return en.Name(languageTag)
		} else {
			languageTag := language.MustParse("en")
			en := display.English.Languages()
			return en.Name(languageTag)
		}
	}

	for _, file := range subtitlesFiles {
		addFeatureTag("Has subtitles")
		heresphereSubtitlesFiles = append(heresphereSubtitlesFiles, HeresphereSubtitles{
			Name:     file.Filename,
			Language: getLanguage(file.Filename),
			URL:      fmt.Sprintf("%v://%v/api/dms/file/%v", getProto(ctx, req), req.Request.Host, file.ID),
		})
	}

	hspUrl := ""
	var hspFiles []models.File
	hspFiles, err = scene.GetHSPFiles(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to get HSP files", "error", err)
		return
	}

	if len(hspFiles) > 0 {
		addFeatureTag("Has HSP file")
		hspUrl = fmt.Sprintf("%v://%v/api/dms/file/%v", getProto(ctx, req), req.Request.Host, hspFiles[0].ID)
	}

	var projection string = "equirectangular"
	var stereo string = "sbs"
	fov := 180.0
	lens := "Linear"

	if len(videoFiles) == 0 {
		videoFiles = append(videoFiles, models.File{})
	}
	switch videoFiles[0].VideoProjection {
	case "flat":
		addFeatureTag("Flat video")
		projection = "perspective"
		stereo = "mono"

	case "180_mono":
		addFeatureTag("FOV: 180°")
		projection = "equirectangular"
		stereo = "mono"

	case "360_mono":
		addFeatureTag("FOV: 360°")
		projection = "equirectangular360"
		stereo = "mono"

	case "180_sbs":
		addFeatureTag("FOV: 180°")
		projection = "equirectangular"

	case "360_tb":
		addFeatureTag("FOV: 360°")
		projection = "equirectangular360"
		stereo = "tb"

	case "mkx200":
		addFeatureTag("FOV: 200°")
		projection = "fisheye"
		fov = 200.0
		lens = "MKX200"

	case "mkx220":
		addFeatureTag("FOV: 220°")
		projection = "fisheye"
		fov = 220.0
		lens = "MKX220"

	case "vrca220":
		addFeatureTag("FOV: 220°")
		projection = "fisheye"
		fov = 220.0
		lens = "VRCA220"

	case "rf52":
		addFeatureTag("FOV: 190°")
		projection = "fisheye"
		fov = 190.0

	case "fisheye190":
		addFeatureTag("FOV: 190°")
		projection = "fisheye"
		fov = 190.0

	case "fisheye":
		addFeatureTag("FOV: 180°")
		projection = "fisheye"
	}

	title := scene.Title
	thumbnailURL := getProto(ctx, req) + "://" + req.Request.Host + "/img/scene-" + scene.SceneID + "/700x/" + strings.Replace(scene.CoverURL, "://", ":/", -1)

	if scene.IsScripted {
		title = scene.GetFunscriptTitle(ctx)
		if config.Config.Interfaces.DeoVR.RenderHeatmaps {
			thumbnailURL = getProto(ctx, req) + "://" + req.Request.Host + "/imghm/" + fmt.Sprint(scene.ID) + "/" + strings.Replace(scene.CoverURL, "://", ":/", -1)
		}
	}

	if scene.Watchlist {
		addFeatureTag("Watchlist")
	}
	if scene.Trailerlist {
		addFeatureTag("Trailer List")
	}

	if scene.ReleaseDate.Year() > 1900 {
		addFeatureTag("Month: " + scene.ReleaseDate.Format("2006-01"))
		addFeatureTag("Year: " + scene.ReleaseDate.Format("2006"))
	}

	var alphaPackedSettings *HereSphereAlphaPackedSettings = nil
	if videoFiles[0].HasAlpha {
		alphaPackedSettings = &HereSphereAlphaPackedSettings{DefaultSettings: true}
		addFeatureTag("Is Alpha Passthrough")
	} else if gjson.Valid(scene.ChromaKey) {
		result := gjson.Get(scene.ChromaKey, "hasAlpha")
		if result.Exists() && result.Bool() {
			alphaPackedSettings = &HereSphereAlphaPackedSettings{DefaultSettings: true}
			addFeatureTag("Is Alpha Passthrough")
		}
	}

	for f := range features {
		tags = append(tags, HeresphereTag{
			Name: "Feature:" + f,
		})
	}

	video := HeresphereVideo{
		Access:               1,
		Title:                title,
		Description:          scene.Synopsis,
		ThumbnailImage:       thumbnailURL,
		DateReleased:         scene.ReleaseDate.Format("2006-01-02"),
		DateAdded:            scene.AddedDate.Format("2006-01-02"),
		DurationMilliseconds: uint(videoLength * 1000),
		Rating:               scene.StarRating,
		IsFavorite:           scene.Favourite,
		Projection:           projection,
		Stereo:               stereo,
		FOV:                  fov,
		Lens:                 lens,
		HspUrl:               hspUrl,
		Scripts:              heresphereScriptFiles,
		Subtitles:            heresphereSubtitlesFiles,
		Tags:                 tags,
		Media:                media,
		AlphaPackedSettings:  alphaPackedSettings,
		WriteFavorite:        config.Config.Interfaces.Heresphere.AllowFavoriteUpdates,
		WriteRating:          config.Config.Interfaces.Heresphere.AllowRatingUpdates,
		WriteTags:            config.Config.Interfaces.Heresphere.AllowTagUpdates || config.Config.Interfaces.Heresphere.AllowCuepointUpdates || config.Config.Interfaces.Heresphere.AllowWatchlistUpdates || config.Config.Web.SceneTrailerlist,
		WriteHSP:             config.Config.Interfaces.Heresphere.AllowHspData,
	}

	if scene.HasVideoPreview {
		video.ThumbnailVideo = fmt.Sprintf("%v://%v/api/dms/preview/%v", getProto(ctx, req), req.Request.Host, scene.SceneID)
	}

	resp.WriteHeaderAndEntity(http.StatusOK, video)
}

func copyVideoSourceResponse(ctx context.Context, sources models.VideoSourceResponse, media []HeresphereMedia) []HeresphereMedia {
	ctx, span := XBVRTrace.Start(ctx, "api.copyVideoSourceResponse")
	defer span.End()
	if len(sources.VideoSources) > 0 {
		for _, source := range sources.VideoSources {
			var hsp HeresphereMedia
			hsp.Name = source.Quality
			hspSource := HeresphereSource{
				URL: source.URL,
			}
			hsp.Sources = append(hsp.Sources, hspSource)
			media = append(media, hsp)
		}
	}
	return media
}

var lockHeresphereUpdates sync.Mutex

func ProcessHeresphereUpdates(ctx context.Context, scene *models.Scene, requestData HereSphereAuthRequest, videoFile models.File) {
	ctx, span := XBVRTrace.Start(ctx, "api.ProcessHeresphereUpdates")
	defer span.End()
	db, _ := models.GetDB(ctx)

	if requestData.IsFavorite != nil && *requestData.IsFavorite != scene.Favourite && config.Config.Interfaces.Heresphere.AllowFavoriteUpdates {
		scene.Favourite = *requestData.IsFavorite
		scene.Save(ctx)
	}
	if requestData.Rating != nil && *requestData.Rating != scene.StarRating && config.Config.Interfaces.Heresphere.AllowRatingUpdates {
		scene.StarRating = *requestData.Rating
		scene.Save(ctx)
	}

	if requestData.Tags != nil && (config.Config.Interfaces.Heresphere.AllowTagUpdates || config.Config.Interfaces.Heresphere.AllowCuepointUpdates || config.Config.Interfaces.Heresphere.AllowWatchlistUpdates || config.Config.Web.SceneTrailerlist) {
		// need lock, heresphere can send a second post too soon
		lockHeresphereUpdates.Lock()
		defer lockHeresphereUpdates.Unlock()
	}
	if requestData.Tags != nil && config.Config.Interfaces.Heresphere.AllowTagUpdates {
		var newTags []string

		// need to reread the tags, to handle muti threading issues and the scene record may have changed
		// just preload the tags, preload all associations and the scene, does not reread the tags?, so just get them and update the scene
		var tmp models.Scene
		tmp, _ = gorm.G[models.Scene](db).Preload("Tags", nil).Where("id = ?", scene.ID).First(ctx)
		scene.Tags = tmp.Tags

		for _, tag := range *requestData.Tags {
			if strings.HasPrefix(strings.ToLower(tag.Name), "category:") {
				newTags = append(newTags, tag.Name[9:])
			}
		}
		ProcessTagChanges(ctx, scene, &newTags, db)
		scene.Save(ctx)
	}

	if requestData.Tags != nil && (config.Config.Interfaces.Heresphere.AllowWatchlistUpdates || config.Config.Web.SceneTrailerlist) {
		// need to reread the tags, to handle muti threading issues and the scene record may have changed
		// just preload the tags, preload all associations and the scene, does not reread the tags?, so just get them and update the scene
		var tmp models.Scene
		tmp, _ = gorm.G[models.Scene](db).Preload("Tags", nil).Where("id = ?", scene.ID).First(ctx)
		scene.Tags = tmp.Tags

		watchlist := false
		trailerlist := false
		for _, tag := range *requestData.Tags {
			if strings.HasPrefix(strings.ToLower(tag.Name), "feature:watchlist") {
				watchlist = true
			}
			if strings.HasPrefix(strings.ToLower(tag.Name), "feature:trailer list") {
				trailerlist = true
			}
		}
		if scene.Watchlist != watchlist && config.Config.Interfaces.Heresphere.AllowWatchlistUpdates {
			scene.Watchlist = watchlist
			scene.Save(ctx)
		}
		if scene.Trailerlist != trailerlist && config.Config.Web.SceneTrailerlist {
			scene.Trailerlist = trailerlist
			scene.Save(ctx)
		}
	}

	if requestData.Tags != nil && config.Config.Interfaces.Heresphere.AllowCuepointUpdates {
		// need to reread the cuepoints, to handle muti threading issues and the scene record may have changed
		// just preload the cuepoint, preload all associations and the scene, does not reread the cuepoint?, so just get them and update the scene
		_, _ = gorm.G[models.Scene](db).Preload("Cuepoints", func(db gorm.PreloadBuilder) error { db.Where("track is not null"); return nil }).Where("id = ?", scene.ID).First(ctx)

		var replacementCuepoints []models.SceneCuepoint
		endpos := findEndPos(ctx, requestData)
		firstTrack := findTheMainTrack(ctx, requestData)
		// build new list of cuepoints
		newTrack := -1
		lastTrack := -1
		for _, tag := range *requestData.Tags {
			if !strings.Contains(tag.Name, ":") || (strings.HasPrefix(tag.Name, "Talent:") && tag.StartMilliseconds != 0 && tag.EndMilliseconds != endpos) {
				if lastTrack != int(*tag.Track) {
					// adjust track numbers, starting at track 0
					lastTrack = int(*tag.Track)
					newTrack += 1
				}
				*tag.Track = newTrack
				if strings.HasPrefix(tag.Name, "Talent:") {
					// allows users to create a Cuepoint with the Talent: tags, but remove the prefix
					tag.Name = strings.Replace(tag.Name, "Talent:", "", 1)
				}
				if *tag.Track <= firstTrack+1000 {
					var trackNo uint
					if tag.Track != nil {
						trackNo = uint(*tag.Track)
					}
					replacementCuepoints = append(replacementCuepoints, models.SceneCuepoint{SceneID: scene.ID, TimeStart: float64(tag.StartMilliseconds) / 1000, Name: tag.Name, Track: &trackNo, TimeEnd: float64(tag.EndMilliseconds) / 1000, Rating: tag.Rating})
				} else {
					// allow for multi track, merge into the main cuepoint name
					if tag.StartMilliseconds > 0 || tag.EndMilliseconds < endpos {
						for idx, newtag := range replacementCuepoints {
							// allow 5 seconds lewway to align manually entered tags
							if math.Abs((newtag.TimeStart)-tag.StartMilliseconds/1000) < 5 {
								replacementCuepoints[idx].Name = tag.Name + "-" + replacementCuepoints[idx].Name
							}
						}
					}
				}
			}
		}

		// delete existing HSP cuepoints (track not null)
		var emptyList []models.SceneCuepoint
		scene.Cuepoints = emptyList
		gorm.G[models.SceneCuepoint](db).Where("scene_id = ? and track is not null", scene.ID).Delete(ctx)

		// readd new set
		for _, newCuepoint := range replacementCuepoints {
			db.Model(&scene).Association("Cuepoints").Append(&newCuepoint)
		}

		// delete non-HSP cuepoints (track is null) if the option is set
		if len(scene.Cuepoints) > 0 && !config.Config.Interfaces.Heresphere.RetainNonHSPCuepoints {
			gorm.G[models.SceneCuepoint](db).Where("scene_id = ? and track is null", scene.ID).Delete(ctx)
		}
	}

	if requestData.DeleteFiles != nil && config.Config.Interfaces.Heresphere.AllowFileDeletes {
		slog.InfoContext(ctx, "Got request by HereSphere to delete files for scene", "scene", scene.ID)
		for _, sceneFile := range scene.Files {
			removeFileByFileId(ctx, sceneFile.ID)
		}
	}

	if requestData.Hsp != nil && config.Config.Interfaces.Heresphere.AllowHspData {
		if len(scene.Files) == 0 {
			slog.ErrorContext(ctx, "Cannot save hsp data for scene: scene has no files", "scene", scene.ID)
			return
		}
		hspContent, err := base64.StdEncoding.DecodeString(*requestData.Hsp)
		if err != nil {
			slog.ErrorContext(ctx, "Error decoding heresphere hsp data", "error", err)
		}

		fName := filepath.Join(scene.Files[0].Path, strings.TrimSuffix(scene.Files[0].Filename, filepath.Ext(videoFile.Filename))+".hsp")
		os.WriteFile(fName, hspContent, 0644)

		tasks.ScanLocalHspFile(ctx, fName, videoFile.VolumeID, scene.ID)
	}
}

func findTheMainTrack(ctx context.Context, requestData HereSphereAuthRequest) int {
	ctx,
		// 99% of the time we want Track 0, but the user may have deleted and added whole track
		span := XBVRTrace.Start(ctx, "api.findTheMainTrack")
	defer span.End()

	// find the max duration
	endpos := findEndPos(ctx, requestData)
	for _, tag := range *requestData.Tags {
		if endpos < tag.EndMilliseconds {
			endpos = tag.EndMilliseconds
		}
	}

	// find the best track
	likelyTrack := 9999
	alternateTrack := 9999

	for _, tag := range *requestData.Tags {
		if (tag.StartMilliseconds > 0 || tag.EndMilliseconds < endpos) && !strings.Contains(tag.Name, ":") {
			return *tag.Track
		}

		if (tag.StartMilliseconds > 0 || tag.EndMilliseconds < endpos) && likelyTrack > *tag.Track {
			likelyTrack = *tag.Track
		}
		if !strings.Contains(tag.Name, ":") && alternateTrack > *tag.Track {
			alternateTrack = *tag.Track
		}
	}

	if likelyTrack < 9999 {
		return likelyTrack
	}

	if alternateTrack < 9999 {
		return likelyTrack
	}

	return -1
}

func findEndPos(ctx context.Context, requestData HereSphereAuthRequest) float64 {
	ctx,
		// find the max duration
		span := XBVRTrace.Start(ctx, "api.findEndPos")
	defer span.End()

	endpos := float64(0)
	for _, tag := range *requestData.Tags {
		if endpos < tag.EndMilliseconds {
			endpos = tag.EndMilliseconds
		}
	}
	return endpos
}

func (i HeresphereResource) getHeresphereLibrary(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.HeresphereResource.getHeresphereLibrary")
	defer span.End()
	slog.InfoContext(ctx, "getHeresphereLibrary called", "enabled", config.Config.Interfaces.DeoVR.Enabled)
	if !config.Config.Interfaces.DeoVR.Enabled {
		return
	}

	db, _ := models.GetDB(ctx)

	var sceneLists []HeresphereListScenes

	var savedPlaylists []models.Playlist
	savedPlaylists, _ = gorm.G[models.Playlist](db).Where("is_deo_enabled = ?", true).Order("ordering asc").Find(ctx)

	for i := range savedPlaylists {
		var r models.RequestSceneList

		if err := json.Unmarshal([]byte(savedPlaylists[i].SearchParams), &r); err == nil {
			r.IsAccessible = optional.NewBool(true)
			r.IsAvailable = optional.NewBool(true)

			list := models.QuerySceneIDs(ctx, r)

			for i := range list {
				list[i] = fmt.Sprintf("%v://%v/heresphere/%v", getProto(ctx, req), req.Request.Host, list[i])
			}

			sceneLists = append(sceneLists, HeresphereListScenes{
				Name: savedPlaylists[i].Name,
				List: list,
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

	if len(unmatched) > 0 {
		list := make([]string, len(unmatched))
		for i := range unmatched {
			url := fmt.Sprintf("%v://%v/heresphere/file/%v", getProto(ctx, req), req.Request.Host, unmatched[i].ID)
			list[i] = url
		}

		sceneLists = append(sceneLists, HeresphereListScenes{
			Name: "Unmatched",
			List: list,
		})

	}

	if config.Config.Web.SceneTrailerlist {
		var trailerlist []models.Scene
		db.Preload("Tags").Where("is_available = false and trailer_source != '' and (trailerlist )").Order("updated_at desc").Find(&trailerlist)
		if len(trailerlist) > 0 {
			var list []string
			for i := range trailerlist {
				downloadTag := false
				for _, tag := range trailerlist[i].Tags {
					if tag.Name == "download" {
						downloadTag = true
					}
				}
				if !downloadTag {
					url := fmt.Sprintf("%v://%v/heresphere/%v", getProto(ctx, req), req.Request.Host, trailerlist[i].ID)
					list = append(list, url)
				}
			}

			sceneLists = append(sceneLists, HeresphereListScenes{
				Name: "Trailers",
				List: list,
			})

		}
	}

	resp.WriteHeaderAndEntity(http.StatusOK, HeresphereLibrary{
		Access:  1,
		Library: sceneLists,
	})
}

func findTrack(ctx context.Context, indexpos int, cuepointCount int, name string, trackAssignments *[]string, scene models.Scene) (int, bool) {
	ctx,
		// find the track number to use for the actor, actors get their own track
		span := XBVRTrace.Start(ctx, "api.findTrack")
	defer span.End()

	if isCast(ctx, name, scene) {
		if config.Config.Interfaces.Heresphere.MultitrackCastCuepoints {
			return getTrackAssignment(ctx, name, trackAssignments), true
		} else {
			return getTrackAssignment(ctx, "cast", trackAssignments), true
		}
	}

	if !config.Config.Interfaces.Heresphere.MultitrackCuepoints {
		return -1, false
	}
	// if a position & action exist, make the action track zero, it is more likely the main cuepoint
	if cuepointCount > 1 {
		if indexpos == 0 {
			return getTrackAssignment(ctx, fmt.Sprintf("group%v", indexpos), trackAssignments), false
		}
		if indexpos == 1 {
			return 0, false
		}
		getTrackAssignment(ctx, fmt.Sprintf("group%v", indexpos), trackAssignments)
	}
	return 0, false
}

func isCast(ctx context.Context, name string, scene models.Scene) bool {
	ctx,
		// check if the cuepoint is the same as a cast members name
		span := XBVRTrace.Start(ctx, "api.isCast")
	defer span.End()

	for _, cast := range scene.Cast {
		if strings.EqualFold(cast.Name, name) {
			return true
		}
	}
	return false
}

func getTrackAssignment(ctx context.Context, name string, trackAssignments *[]string) int {
	ctx,
		// find tracks allocated track or add a new one
		span := XBVRTrace.Start(ctx, "api.getTrackAssignment")
	defer span.End()

	for idx, track := range *trackAssignments {
		if strings.EqualFold(track, name) {
			return idx + 1
		}
	}
	*trackAssignments = append(*trackAssignments, name)
	return len(*trackAssignments)
}

func (fs *StringOrInt) UnmarshalJSON(data []byte) error {
	var str string
	// Try to unmarshal as a string
	if err := json.Unmarshal(data, &str); err == nil {
		*fs = StringOrInt(str)
		return nil
	}
	// Try to unmarshal as an int
	var num int
	if err := json.Unmarshal(data, &num); err == nil {
		*fs = StringOrInt(fmt.Sprintf("%d", num))
		return nil
	}
	// Return an error if neither worked
	return fmt.Errorf("invalid resolution format: %s", data)
}
