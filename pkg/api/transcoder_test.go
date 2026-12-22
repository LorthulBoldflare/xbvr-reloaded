package api

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/transcode"
)

func setupSceneFileEndpointDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(
		&models.Scene{}, &models.File{}, &models.SceneCuepoint{},
		&models.Tag{}, &models.Actor{}, &models.History{}, &models.Volume{},
	); err != nil {
		t.Fatal(err)
	}
	scene := models.Scene{ID: 55, SceneID: "slr-55", Title: "Scene 55"}
	if err := db.Create(&scene).Error; err != nil {
		t.Fatal(err)
	}
	files := []models.File{
		{
			SceneID: 55, Type: "video", Path: "/library/vr", Filename: "small.mp4",
			Size: 100, VideoWidth: 2048, VideoHeight: 1024,
		},
		{
			SceneID: 55, Type: "video", Path: "/library/vr", Filename: "big.mp4",
			Size: 200, VideoWidth: 8192, VideoHeight: 4096,
		},
		{
			SceneID: 55, Type: "video", Path: "/library/vr",
			Filename: "XBVR_transcode_metaquest3_slr-55_hevc_2048-180_sbs.mp4",
			Size:     300, VideoWidth: 4096, VideoHeight: 2048,
		},
	}
	for i := range files {
		if err := db.Create(&files[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	restore := models.SetCommonDBForTests(t.Context(), db)
	t.Cleanup(restore)
}

func TestTranscoderPreviewRecoveryStatusCodes(t *testing.T) {
	setupSceneFileEndpointDB(t)
	prevDir := common.VideoPreviewDir
	common.VideoPreviewDir = t.TempDir()
	t.Cleanup(func() { common.VideoPreviewDir = prevDir })

	r := gin.New()
	TranscoderResource{}.RegisterRoutes(r.Group("/api/transcoder"))
	const jobID = "pre-restart-preview"
	const filename = "slr-77.mp4"
	progressBody := func() string {
		b, _ := json.Marshal(transcode.Progress{
			ClientID:        "worker",
			Kind:            "preview",
			SceneID:         "slr-77",
			PreviewFilename: filename,
		})
		return string(b)
	}
	postProgress := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/transcoder/jobs/"+jobID+"/progress", strings.NewReader(progressBody()))
		req.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, req)
		return rec
	}
	postPreview := func(content string, includeHint bool) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		_ = w.WriteField("client_id", "worker")
		if includeHint {
			_ = w.WriteField("kind", "preview")
			_ = w.WriteField("scene_id", "slr-77")
			_ = w.WriteField("preview_filename", filename)
		}
		part, _ := w.CreateFormFile("file", "preview.mp4")
		_, _ = part.Write([]byte(content))
		_ = w.Close()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/transcoder/jobs/"+jobID+"/preview", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		r.ServeHTTP(rec, req)
		return rec
	}

	if rec := postProgress(); rec.Code != http.StatusOK {
		t.Fatalf("missing preview progress status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if rec := postPreview("first-preview", true); rec.Code != http.StatusOK {
		t.Fatalf("missing preview upload status = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	got, err := os.ReadFile(filepath.Join(common.VideoPreviewDir, filename))
	if err != nil || string(got) != "first-preview" {
		t.Fatalf("stored preview = %q err=%v", got, err)
	}
	if rec := postProgress(); rec.Code != http.StatusConflict {
		t.Fatalf("stored preview progress status = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	if rec := postPreview("second-preview", true); rec.Code != http.StatusConflict {
		t.Fatalf("stored preview upload status = %d (%s), want 409", rec.Code, rec.Body.String())
	}
	got, _ = os.ReadFile(filepath.Join(common.VideoPreviewDir, filename))
	if string(got) != "first-preview" {
		t.Fatalf("stored preview was overwritten: %q", got)
	}
	if rec := postPreview("no-hint", false); rec.Code != http.StatusNotFound {
		t.Fatalf("upload without preview identity status = %d (%s), want 404", rec.Code, rec.Body.String())
	}
}

func TestTranscoderSceneFileEndpoint(t *testing.T) {
	setupSceneFileEndpointDB(t)
	r := gin.New()
	TranscoderResource{}.RegisterRoutes(r.Group("/api/transcoder"))

	t.Run("returns largest non-transcode video file", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/transcoder/scene/slr-55/file", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
		}
		var got transcode.SceneFile
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.SceneID != "slr-55" || got.Filename != "big.mp4" {
			t.Fatalf("got %+v", got)
		}
		if got.Size != 200 || got.Width != 8192 || got.Height != 4096 {
			t.Fatalf("metadata: %+v", got)
		}
		if got.Path != "/library/vr/big.mp4" {
			t.Fatalf("path = %q", got.Path)
		}
	})

	t.Run("unknown scene is 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/transcoder/scene/slr-nope/file", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (%s)", rec.Code, rec.Body.String())
		}
	})
}
