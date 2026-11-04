package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/markphelps/optional"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/tasks"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

type RequestMatchFile struct {
	SceneID string `json:"scene_id"`
	FileID  uint   `json:"file_id"`
}

type RequestUnmatchFile struct {
	FileID uint `json:"file_id"`
}

type RequestFileList struct {
	State       optional.String   `json:"state"`
	CreatedDate []optional.String `json:"createdDate"`
	Sort        optional.String   `json:"sort"`
	Resolutions []optional.String `json:"resolutions"`
	Framerates  []optional.String `json:"framerates"`
	Bitrates    []optional.String `json:"bitrates"`
	Filename    optional.String   `json:"filename"`
}

type FilesResource struct{}

// applyFileSort applies the sort requested by the file-list UI to the query.
// Duration sorting mirrors the scene list (model_scene.go): files whose play
// length is unknown (video_duration <= 0) are pushed to the bottom in both
// directions, so the meaningful durations are ordered on the returned pages.
func applyFileSort(tx *gorm.DB, sort string) *gorm.DB {
	switch sort {
	case "filename_asc":
		tx = tx.Order("filename asc")
	case "filename_desc":
		tx = tx.Order("filename desc")
	case "created_time_asc":
		tx = tx.Order("created_time asc")
	case "created_time_desc":
		tx = tx.Order("created_time desc")
	case "duration_asc":
		tx = tx.Order("case when files.video_duration <= 0 then 1 else 0 end asc").Order("case when files.video_duration > 0 then files.video_duration end asc")
	case "duration_desc":
		tx = tx.Order("case when files.video_duration <= 0 then 1 else 0 end asc").Order("case when files.video_duration > 0 then files.video_duration end desc")
	case "size_asc":
		tx = tx.Order("size asc")
	case "size_desc":
		tx = tx.Order("size desc")
	case "video_height_asc":
		tx = tx.Order("video_height asc")
	case "video_height_desc":
		tx = tx.Order("video_height desc")
	case "video_width_asc":
		tx = tx.Order("video_width asc")
	case "video_width_desc":
		tx = tx.Order("video_width desc")
	case "video_bitrate_asc":
		tx = tx.Order("video_bit_rate asc")
	case "video_bitrate_desc":
		tx = tx.Order("video_bit_rate desc")
	case "video_avgfps_val_asc":
		tx = tx.Order("video_avg_frame_rate_val asc")
	case "video_avgfps_val_desc":
		tx = tx.Order("video_avg_frame_rate_val desc")
	}
	return tx
}

func (i FilesResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.POST("/list", i.listFiles)
	r.POST("/match", i.matchFile)
	r.POST("/unmatch", i.unmatchFile)
	r.GET("/file/:file-id", i.getFile)
	r.DELETE("/file/:file-id", i.removeFile)
}

func (i FilesResource) getFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.FilesResource.getFile")
	defer span.End()
	var file models.File

	id, err := strconv.Atoi(c.Param("file-id"))
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse file id", "error", err)
		return
	}

	_ = file.GetIfExistByPK(ctx, uint(id))

	c.JSON(http.StatusOK, file)
}

func (i FilesResource) listFiles(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.FilesResource.listFiles")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var r RequestFileList
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var files []models.File
	tx := db.Model(&files)

	// State
	switch r.State.OrElse("") {
	case "matched":
		tx = tx.Where("files.scene_id != 0")
	case "unmatched":
		tx = tx.Where("files.scene_id = 0")
	}

	// Resolution
	resolutionClauses := []string{}
	if len(r.Resolutions) > 0 {
		for _, resolution := range r.Resolutions {
			if resolution.OrElse("") == "below4k" {
				resolutionClauses = append(resolutionClauses, "video_height between 0 and 1899")
			}
			if resolution.OrElse("") == "4k" {
				resolutionClauses = append(resolutionClauses, "video_height between 1900 and 2449")
			}
			if resolution.OrElse("") == "5k" {
				resolutionClauses = append(resolutionClauses, "video_height between 2450 and 2899")
			}
			if resolution.OrElse("") == "6k" {
				resolutionClauses = append(resolutionClauses, "video_height between 2900 and 3299")
			}
			if resolution.OrElse("") == "above6k" {
				resolutionClauses = append(resolutionClauses, "video_height between 3300 and 9999")
			}
		}
		tx = tx.Where("(" + strings.Join(resolutionClauses, " OR ") + ") AND video_height != 0")
	}

	// Bitrate
	bitrateClauses := []string{}
	if len(r.Bitrates) > 0 {
		for _, bitrate := range r.Bitrates {
			if bitrate.OrElse("") == "low" {
				bitrateClauses = append(bitrateClauses, "video_bit_rate between 0 and 14999999")
			}
			if bitrate.OrElse("") == "medium" {
				bitrateClauses = append(bitrateClauses, "video_bit_rate between 15000000 and 24999999")
			}
			if bitrate.OrElse("") == "high" {
				bitrateClauses = append(bitrateClauses, "video_bit_rate between 25000000 and 35000000")
			}
			if bitrate.OrElse("") == "ultra" {
				bitrateClauses = append(bitrateClauses, "video_bit_rate between 35000001 and 999999999")
			}
		}
		tx = tx.Where("(" + strings.Join(bitrateClauses, " OR ") + ") AND video_bit_rate != 0")
	}

	// Framerate
	framerateClauses := []string{}
	if len(r.Framerates) > 0 {
		for _, framerate := range r.Framerates {
			if framerate.OrElse("") == "30fps" {
				framerateClauses = append(framerateClauses, "video_avg_frame_rate_val = 30.0")
			}
			if framerate.OrElse("") == "60fps" {
				framerateClauses = append(framerateClauses, "video_avg_frame_rate_val = 60.0")
			}
			if framerate.OrElse("") == "other" {
				framerateClauses = append(framerateClauses, "(video_avg_frame_rate_val != 30.0 AND video_avg_frame_rate_val != 60.0)")
			}
		}
		tx = tx.Where("(" + strings.Join(framerateClauses, " OR ") + ") AND video_avg_frame_rate_val != 0")
	}

	// Filename
	if len(r.Filename.OrElse("")) > 0 {
		tx = tx.Where("filename like ?", "%"+r.Filename.OrElse("")+"%")
	}

	// Creation date
	if len(r.CreatedDate) == 2 {
		t0, _ := time.Parse(time.RFC3339, r.CreatedDate[0].OrElse(""))
		t1, _ := time.Parse(time.RFC3339, r.CreatedDate[1].OrElse(""))
		tx = tx.Where("files.created_time > ? AND files.created_time < ?", t0, t1)
	}

	// Sorting
	tx = applyFileSort(tx, r.Sort.OrElse(""))

	tx.Find(&files)

	c.JSON(http.StatusOK, files)
}

func (i FilesResource) matchFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.FilesResource.matchFile")
	defer span.End()
	var r RequestMatchFile
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	if err := MatchFileToScene(ctx, r.SceneID, r.FileID); err != nil {
		slog.ErrorContext(ctx, "Failed to match file to scene", "error", err)
		return
	}

	c.JSON(http.StatusOK, nil)
}

// MatchFileToScene assigns a file (by primary key) to a scene (by its string
// scene id): it links the file record, adds the filename to the scene's known
// filenames so the file is rediscovered when moved, records a "match" action
// and updates the scene's availability status.
func MatchFileToScene(ctx context.Context, sceneID string, fileID uint) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "api.MatchFileToScene")

	// Assign Scene to File
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	db, _ := models.GetDB(ctx)

	var scene models.Scene
	err := scene.GetIfExist(ctx, sceneID)
	if err != nil {
		return err
	}

	var f models.File
	f, err = gorm.G[models.File](db).Preload("Volume", nil).Where("id = ?", fileID).First(ctx)
	if err == nil {
		f.SceneID = scene.ID
		f.Save(ctx)
	}

	// Add File to the list of Scene filenames so it will be discovered when file is moved
	var pfTxt []string
	err = json.Unmarshal([]byte(scene.FilenamesArr), &pfTxt)
	if err != nil {
		return err
	}

	pfTxt = append(pfTxt, f.Filename)
	tmp, err := json.Marshal(pfTxt)
	if err == nil {
		scene.FilenamesArr = string(tmp)
	}

	models.AddAction(ctx, scene.SceneID, "match", "filenames_arr", scene.FilenamesArr)

	// Finally, update scene available/accessible status
	scene.UpdateStatus(ctx)

	// "Transcode on Match": if enabled and the matched file is a red/orange
	// candidate, enqueue a transcode for it (duplicate outputs are skipped
	// by the executor). Detached so the match response is not delayed.
	if f.ID != 0 {
		go func(scene models.Scene, file models.File) {
			ctx, span := DetachedSpan(ctx, "api.MatchFileToScene.transcodeOnMatch")
			defer span.End()
			tasks.EnqueueTranscodeOnMatch(ctx, scene, file)
		}(scene, f)
	}

	return nil
}

func (i FilesResource) unmatchFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.FilesResource.unmatchFile")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var r RequestUnmatchFile
	err := c.ShouldBindJSON(&r)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to read request entity", "error", err)
		return
	}

	var f models.File
	err = db.Preload("Volume").Where(&models.File{ID: r.FileID}).First(&f).Error
	var sceneID uint = 0
	if err == nil {
		sceneID = f.SceneID
		if sceneID != 0 {
			f.SceneID = 0
			f.Save(ctx)
		}

	}

	var scene models.Scene
	if sceneID != 0 {
		err = scene.GetIfExistByPK(ctx, sceneID)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to load scene", "error", err)
			return
		}

		// Remove File from the list of Scene filenames so it will be not be auto-matched again
		var pfTxt []string
		err = json.Unmarshal([]byte(scene.FilenamesArr), &pfTxt)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to unmarshal filenames arr", "error", err)
			return
		}

		var newFilenamesArr []string

		for _, fn := range pfTxt {
			if fn != f.Filename {
				newFilenamesArr = append(newFilenamesArr, fn)
			}
		}

		tmp, err := json.Marshal(newFilenamesArr)
		if err == nil {
			scene.FilenamesArr = string(tmp)
		}

		models.AddAction(ctx, scene.SceneID, "unmatch", "filenames_arr", scene.FilenamesArr)

		// Finally, update scene available/accessible status
		scene.UpdateStatus(ctx)
	}

	c.JSON(http.StatusOK, scene)
}

func (i FilesResource) removeFile(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.FilesResource.removeFile")
	defer span.End()
	fileId, err := strconv.Atoi(c.Param("file-id"))
	if err != nil {
		return
	}
	scene := removeFileByFileId(ctx, uint(fileId))
	c.JSON(http.StatusOK, scene)
}
func removeFileByFileId(ctx context.Context, fileId uint) models.Scene {
	ctx, span := XBVRTrace.Start(ctx, "api.removeFileByFileId")
	defer span.End()

	var scene models.Scene
	var file models.File
	db, _ := models.GetDB(ctx)

	file, err := gorm.G[models.File](db).Preload("Volume", nil).Where("id = ?", fileId).First(ctx)
	if err == nil {

		slog.InfoContext(ctx, "Deleting file", "path", filepath.Join(file.Path, file.Filename))
		deleted := false
		switch file.Volume.Type {
		case "local":
			err := os.Remove(filepath.Join(file.Path, file.Filename))
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				deleted = true
			} else {
				slog.ErrorContext(ctx, "error deleting file", "error", err)
			}
		case "putio":
			id, err := strconv.ParseInt(file.Path, 10, 64)
			if err != nil {
				return scene
			}
			client := file.Volume.GetPutIOClient(ctx)
			err = client.Files.Delete(ctx, id)
			if err == nil {
				deleted = true
			} else {
				slog.ErrorContext(ctx, "error deleting file", "error", err)
			}
		}

		if deleted {
			_, _ = gorm.G[models.File](db).Where("id = ?", file.ID).Delete(ctx)
			if file.SceneID != 0 {
				scene.GetIfExistByPK(ctx, file.SceneID)
				scene.UpdateStatus(ctx)
			}
		}
	} else {
		slog.ErrorContext(ctx, "error deleting file", "error", err)
	}
	return scene
}
