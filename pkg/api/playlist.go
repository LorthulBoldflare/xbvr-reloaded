package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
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

func (i PlaylistResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.GET("", i.listPlaylists)
	r.GET("/:playlist_type", i.listPlaylists)
	r.POST("", i.createPlaylist)
	r.PUT("/:playlist-id", i.updatePlaylist)
	r.DELETE("/:playlist-id", i.removePlaylist)
}

func (i PlaylistResource) listPlaylists(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.listPlaylists")
	defer span.End()
	db, _ := models.GetDB(ctx)
	playlistType := c.Param("playlist_type")
	if playlistType == "" {
		playlistType = "scene"
	}

	var playlists []models.Playlist
	playlists, _ = gorm.G[models.Playlist](db).Where("playlist_type = ?", playlistType).Order("ordering asc").Find(ctx)

	c.JSON(http.StatusOK, playlists)
}

func (i PlaylistResource) createPlaylist(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.createPlaylist")
	defer span.End()
	var r CreateUpdatePlaylistRequest
	err := c.ShouldBindJSON(&r)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}

	if r.PlaylistType == "" {
		r.PlaylistType = "scene"
	}
	nv := models.Playlist{Name: r.Name, IsDeoEnabled: r.IsDeoEnabled, IsSmart: r.IsSmart, PlaylistType: r.PlaylistType, SearchParams: r.SearchParams}
	nv.Save(ctx)

	c.JSON(http.StatusOK, nv)
}

func (i PlaylistResource) updatePlaylist(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.updatePlaylist")
	defer span.End()
	id, err := strconv.Atoi(c.Param("playlist-id"))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	var r CreateUpdatePlaylistRequest
	err = c.ShouldBindJSON(&r)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}

	db, _ := models.GetDB(ctx)

	playlist := models.Playlist{}
	playlist, err = gorm.G[models.Playlist](db).Where("id = ?", id).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.Status(http.StatusNotFound)
		return
	}

	playlist.Name = r.Name
	playlist.SearchParams = r.SearchParams
	playlist.IsDeoEnabled = r.IsDeoEnabled
	playlist.Save(ctx)

	c.JSON(http.StatusOK, playlist)
}

func (i PlaylistResource) removePlaylist(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.PlaylistResource.removePlaylist")
	defer span.End()
	id, err := strconv.Atoi(c.Param("playlist-id"))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	db, _ := models.GetDB(ctx)

	playlist := models.Playlist{}
	playlist, err = gorm.G[models.Playlist](db).Where("id = ?", id).First(ctx)

	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.Status(http.StatusNotFound)
		return
	}

	db.Where("id = ?", id).Delete(models.Playlist{})
	db.Delete(&playlist)

	c.Status(http.StatusOK)
}
