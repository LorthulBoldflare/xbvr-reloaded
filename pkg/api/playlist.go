package api

import (
	"errors"
	"net/http"
	"strconv"

	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"

	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"gorm.io/gorm"
)

type CreateUpdatePlaylistRequest struct {
	Name         string `json:"name"`
	IsSmart      bool   `json:"is_smart"`
	IsDeoEnabled bool   `json:"is_deo_enabled"`
	PlaylistType string `json:"playlist_type"`
	SearchParams string `json:"search_params"`
}

type PlaylistResource struct{}

func (i PlaylistResource) WebService() *restful.WebService {
	tags := []string{"Playlist"}

	ws := new(restful.WebService)

	ws.Path("/api/playlist").
		Consumes(restful.MIME_JSON).
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("").To(i.listPlaylists).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes([]models.Playlist{}))

	ws.Route(ws.GET("/{playlist_type}").To(i.listPlaylists).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes([]models.Playlist{}))

	ws.Route(ws.POST("").To(i.createPlaylist).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Playlist{}))

	ws.Route(ws.PUT("/{playlist-id}").To(i.updatePlaylist).
		Param(ws.PathParameter("playlist-id", "Playlist ID").DataType("int")).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(models.Playlist{}))

	ws.Route(ws.DELETE("/{playlist-id}").To(i.removePlaylist).
		Param(ws.PathParameter("playlist-id", "Playlist ID").DataType("int")).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	return ws
}

func (i PlaylistResource) listPlaylists(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.listPlaylists")
	defer span.End()
	db, _ := models.GetDB(ctx)
	playlistType := req.PathParameter("playlist_type")
	if playlistType == "" {
		playlistType = "scene"
	}

	var playlists []models.Playlist
	playlists, _ = gorm.G[models.Playlist](db).Where("playlist_type = ?", playlistType).Order("ordering asc").Find(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, playlists)
}

func (i PlaylistResource) createPlaylist(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.createPlaylist")
	defer span.End()
	var r CreateUpdatePlaylistRequest
	err := req.ReadEntity(&r)
	if err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	if r.PlaylistType == "" {
		r.PlaylistType = "scene"
	}
	nv := models.Playlist{Name: r.Name, IsDeoEnabled: r.IsDeoEnabled, IsSmart: r.IsSmart, PlaylistType: r.PlaylistType, SearchParams: r.SearchParams}
	nv.Save(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, nv)
}

func (i PlaylistResource) updatePlaylist(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.updatePlaylist")
	defer span.End()
	id, err := strconv.Atoi(req.PathParameter("playlist-id"))
	if err != nil {
		resp.WriteHeader(http.StatusBadRequest)
		return
	}

	var r CreateUpdatePlaylistRequest
	err = req.ReadEntity(&r)
	if err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}

	db, _ := models.GetDB(ctx)

	playlist := models.Playlist{}
	playlist, err = gorm.G[models.Playlist](db).Where("id = ?", id).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		resp.WriteHeader(http.StatusNotFound)
		return
	}

	playlist.Name = r.Name
	playlist.SearchParams = r.SearchParams
	playlist.IsDeoEnabled = r.IsDeoEnabled
	playlist.Save(ctx)

	resp.WriteHeaderAndEntity(http.StatusOK, playlist)
}

func (i PlaylistResource) removePlaylist(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.removePlaylist")
	defer span.End()
	id, err := strconv.Atoi(req.PathParameter("playlist-id"))
	if err != nil {
		resp.WriteHeader(http.StatusBadRequest)
		return
	}

	db, _ := models.GetDB(ctx)

	playlist := models.Playlist{}
	playlist, err = gorm.G[models.Playlist](db).Where("id = ?", id).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		resp.WriteHeader(http.StatusNotFound)
		return
	}

	db.Where("id = ?", id).Delete(models.Playlist{})
	db.Delete(&playlist)

	resp.WriteHeader(http.StatusOK)
}
