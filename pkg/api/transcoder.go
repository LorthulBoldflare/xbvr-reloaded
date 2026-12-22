package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/tasks"
	"github.com/xbapps/xbvr/pkg/transcode"
)

// TranscoderResource is the pull API used by cmd/xbvr-transcoder. It is
// mounted outside apiAuthMiddleware and authenticated with the transcoder
// bearer token.
type TranscoderResource struct{}

func (i TranscoderResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.POST("/claim", i.claim)
	r.POST("/jobs/:id/progress", i.progress)
	r.POST("/jobs/:id/complete", i.complete)
	r.POST("/jobs/:id/fail", i.fail)
	r.POST("/jobs/:id/preview", i.preview)
	r.GET("/scene/:scene-id/file", i.sceneFile)
}

// sceneFile answers the source file path a transcode job for the scene would
// use. The transcoder's -test-scene diagnostic calls it to check its directory
// mapping and file access against the real filesystem.
func (i TranscoderResource) sceneFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.sceneFile")
	defer span.End()
	sceneID := c.Param("scene-id")
	var scene models.Scene
	var err error
	if strings.Contains(sceneID, "-") {
		err = scene.GetIfExist(ctx, sceneID)
	} else {
		n, perr := strconv.ParseUint(sceneID, 10, 64)
		if perr != nil {
			APIError(c, http.StatusBadRequest, fmt.Errorf("invalid scene id %q", sceneID))
			return
		}
		err = scene.GetIfExistByPK(ctx, uint(n))
	}
	if err != nil || scene.ID == 0 {
		APIError(c, http.StatusNotFound, fmt.Errorf("scene not found: %s", sceneID))
		return
	}
	file, err := tasks.SceneTranscodeSource(ctx, scene)
	if err != nil {
		APIError(c, http.StatusNotFound, err)
		return
	}
	c.JSON(http.StatusOK, transcode.SceneFile{
		SceneID:  scene.SceneID,
		FileID:   file.ID,
		Filename: file.Filename,
		Path:     file.GetPath(ctx),
		Size:     file.Size,
		Width:    file.VideoWidth,
		Height:   file.VideoHeight,
	})
}

func (i TranscoderResource) claim(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.claim")
	defer span.End()
	var r transcode.Claim
	if err := c.ShouldBindJSON(&r); err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	job, ok := tasks.ClaimWork(ctx, r)
	if !ok {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, job)
}

func (i TranscoderResource) progress(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.progress")
	defer span.End()
	var r transcode.Progress
	if err := c.ShouldBindJSON(&r); err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	cancel, err := tasks.ReportProgress(ctx, c.Param("id"), r)
	writeJobResult(c, cancel, err)
}

func (i TranscoderResource) complete(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.complete")
	defer span.End()
	var r transcode.Complete
	if err := c.ShouldBindJSON(&r); err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	cancel, err := tasks.CompleteTranscode(ctx, c.Param("id"), r.ClientID, r.OutputPath)
	writeJobResult(c, cancel, err)
}

func (i TranscoderResource) fail(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.fail")
	defer span.End()
	var r transcode.Fail
	if err := c.ShouldBindJSON(&r); err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	err := tasks.FailWork(ctx, c.Param("id"), r.ClientID, r.Error)
	writeJobResult(c, false, err)
}

func (i TranscoderResource) preview(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.TranscoderResource.preview")
	defer span.End()
	file, _, err := c.Request.FormFile("file")
	if err != nil {
		APIError(c, http.StatusBadRequest, err)
		return
	}
	defer file.Close()
	cancel, err := tasks.SavePreview(ctx, c.Param("id"), tasks.PreviewUpload{
		ClientID: c.PostForm("client_id"),
		Kind:     c.PostForm("kind"),
		SceneID:  c.PostForm("scene_id"),
		Filename: c.PostForm("preview_filename"),
	}, file)
	if err != nil &&
		!errors.Is(err, tasks.ErrUnknownJob) &&
		!errors.Is(err, tasks.ErrNotJobOwner) &&
		!errors.Is(err, tasks.ErrPreviewStored) {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	writeJobResult(c, cancel, err)
}

// writeJobResult answers 200 with cancel only when the user stopped the job.
// An id this process does not know is 404. A different client is 403 and the
// real lease is left alone. A preview that is already stored (or a preview
// progress report once the preview exists) is 409 and tells the worker to
// drop the preview job.
func writeJobResult(c *gin.Context, cancel bool, err error) {
	switch {
	case err == nil:
		c.JSON(http.StatusOK, transcode.Cancel{Cancel: cancel})
	case errors.Is(err, tasks.ErrUnknownJob):
		APIError(c, http.StatusNotFound, err)
	case errors.Is(err, tasks.ErrNotJobOwner):
		APIError(c, http.StatusForbidden, err)
	case errors.Is(err, tasks.ErrPreviewStored):
		APIError(c, http.StatusConflict, err)
	default:
		APIError(c, http.StatusBadRequest, err)
	}
}
