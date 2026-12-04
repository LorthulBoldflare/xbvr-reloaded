package api

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"

	"gorm.io/gorm"

	"github.com/gin-gonic/gin"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/session"
)

type DMSResource struct{}

func (i DMSResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	// NOTE: /file/:file-id is registered WITHOUT the RR trailing-slash twin:
	// the catch-all below already serves /file/<id>/..., and gin panics when a
	// catch-all's parent node gains a "/" child.
	g.GET("/file/:file-id", i.getFile)
	g.GET("/file/:file-id/*filename", i.getFile)
	r.GET("/heatmap/:file-id", i.getHeatmap)
	r.GET("/preview/:scene-id", i.getPreview)
	// The browser readiness probe polls with HEAD, so register it explicitly
	// (http.ServeFile already serves HEAD correctly — headers, no body).
	r.HEAD("/preview/:scene-id", i.getPreview)
}

func (i DMSResource) getPreview(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DMSResource.getPreview")
	defer span.End()
	sceneID := c.Param("scene-id")
	http.ServeFile(c.Writer, c.Request, filepath.Join(common.VideoPreviewDir, fmt.Sprintf("%v.mp4", sceneID)))
}

func (i DMSResource) getHeatmap(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DMSResource.getHeatmap")
	defer span.End()
	fileID := c.Param("file-id")
	http.ServeFile(c.Writer, c.Request, filepath.Join(common.ScriptHeatmapDir, fmt.Sprintf("heatmap-%v.png", fileID)))
}

func (i DMSResource) getFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.DMSResource.getFile")
	defer span.End()
	doNotTrack := c.Query("dnt")
	id, err := strconv.Atoi(c.Param("file-id"))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}

	// Check if scene exist
	db, _ := models.GetDB(ctx)

	f := models.File{}
	err = db.Preload("Volume").First(&f, id).Error

	switch f.Volume.Type {
	case "local":
		// Track current session
		setDeoPlayerHost(ctx, c)
		session.TrackSessionFromFile(ctx, f, doNotTrack)

		if err == gorm.ErrRecordNotFound {
			c.Status(http.StatusNotFound)
			return
		}

		http.ServeFile(c.Writer, c.Request, f.GetPath(ctx))
		// The request context is detached from client disconnects
		// (server.detachRequestCancelMiddleware), so a file session is closed
		// by session.CheckForDeadSession after 60s of inactivity, not here.
	case "putio":
		id, err := strconv.ParseInt(f.Path, 10, 64)
		if err != nil {
			return
		}
		client := f.Volume.GetPutIOClient(ctx)
		url, err := client.Files.URL(ctx, id, false)
		if err != nil {
			return
		}
		http.Redirect(c.Writer, c.Request, url, http.StatusFound)
	}
}
