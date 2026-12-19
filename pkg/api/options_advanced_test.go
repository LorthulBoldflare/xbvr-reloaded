package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
)

// setupAdvancedSaveDB swaps in an in-memory DB with the kvs table so
// config.SaveConfig can persist.
func setupAdvancedSaveDB(t *testing.T) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open("file:" + strings.ReplaceAll(t.Name(), "/", "-") + "?mode=memory&cache=shared"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)

	if err := db.AutoMigrate(&models.KV{}); err != nil {
		t.Fatal(err)
	}

	restore := models.SetCommonDBForTests(context.Background(), db)
	t.Cleanup(func() {
		restore()
		sqlDB.Close()
	})
}

func saveAdvanced(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()

	r := gin.New()
	ConfigResource{}.RegisterRoutes(r.Group("/api/options"))

	req := httptest.NewRequest(http.MethodPut, "http://xbvr.local/api/options/interface/advanced", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestSaveOptionsAdvancedDateFormats(t *testing.T) {
	setupAdvancedSaveDB(t)

	origAdvanced := config.Config.Advanced
	origPublic := config.Config.Server.PublicURL
	t.Cleanup(func() {
		config.Config.Advanced = origAdvanced
		config.Config.Server.PublicURL = origPublic
	})

	cases := []struct {
		name     string
		body     string
		wantDate time.Time
	}{
		{
			name:     "web UI date-only payload",
			body:     `{"stashApiKey":"","ignoreReleasedBefore":"2026-08-28","publicUrl":"https://example.com/"}`,
			wantDate: time.Date(2026, 8, 28, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "old UI RFC3339 payload",
			body:     `{"stashApiKey":"","ignoreReleasedBefore":"2026-08-28T10:00:00Z","publicUrl":"https://example.com"}`,
			wantDate: time.Date(2026, 8, 28, 10, 0, 0, 0, time.UTC),
		},
		{
			name:     "old UI null date clears",
			body:     `{"stashApiKey":"","ignoreReleasedBefore":null,"publicUrl":"https://example.com"}`,
			wantDate: time.Time{},
		},
		{
			name:     "web UI empty date clears",
			body:     `{"stashApiKey":"","ignoreReleasedBefore":"","publicUrl":"https://example.com"}`,
			wantDate: time.Time{},
		},
		{
			name:     "absent publicUrl leaves stored value unchanged",
			body:     `{"stashApiKey":"","ignoreReleasedBefore":"2026-08-28"}`,
			wantDate: time.Date(2026, 8, 28, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			config.Config.Server.PublicURL = "https://previously.stored/"
			config.Config.Advanced.IgnoreReleasedBefore = time.Time{}

			rec := saveAdvanced(t, tc.body)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}

			// The whole save must go through: a decode failure on
			// ignoreReleasedBefore used to abort the handler before
			// publicUrl was applied.
			if !config.Config.Advanced.IgnoreReleasedBefore.Equal(tc.wantDate) {
				t.Errorf("IgnoreReleasedBefore = %v, want %v", config.Config.Advanced.IgnoreReleasedBefore, tc.wantDate)
			}

			wantPublic := "https://previously.stored/"
			if strings.Contains(tc.body, "publicUrl") {
				wantPublic = "https://example.com"
			}
			if config.Config.Server.PublicURL != wantPublic {
				t.Errorf("PublicURL = %q, want %q", config.Config.Server.PublicURL, wantPublic)
			}
		})
	}
}

func TestSaveOptionsAdvancedBackupRetention(t *testing.T) {
	setupAdvancedSaveDB(t)

	origAdvanced := config.Config.Advanced
	t.Cleanup(func() { config.Config.Advanced = origAdvanced })
	prevDir := common.BackupDir
	common.BackupDir = t.TempDir()
	t.Cleanup(func() { common.BackupDir = prevDir })

	// Absent field (old UI payload) must leave the stored value unchanged.
	config.Config.Advanced.BackupRetentionDays = 14
	rec := saveAdvanced(t, `{"stashApiKey":"","ignoreReleasedBefore":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("absent field: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := config.Config.Advanced.BackupRetentionDays; got != 14 {
		t.Fatalf("absent field changed retention to %d", got)
	}

	// Old backup that should be pruned when lowering the period to 1 day.
	oldPath := filepath.Join(common.BackupDir, "xbvr-backup-20200101T000000Z.db")
	if err := os.WriteFile(oldPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	if err := os.Chtimes(oldPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	// Invalid period is rejected before mutating config.
	rec = saveAdvanced(t, `{"stashApiKey":"","ignoreReleasedBefore":"","backupRetentionDays":2}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid retention: status = %d, want 400", rec.Code)
	}
	if got := config.Config.Advanced.BackupRetentionDays; got != 14 {
		t.Fatalf("invalid save changed retention to %d", got)
	}
	if _, err := os.Stat(oldPath); err != nil {
		t.Fatalf("invalid save should not delete backups: %v", err)
	}

	// Changing to 1 day persists and prunes the old backup immediately.
	rec = saveAdvanced(t, `{"stashApiKey":"","ignoreReleasedBefore":"","backupRetentionDays":1}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid retention: status = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := config.Config.Advanced.BackupRetentionDays; got != 1 {
		t.Fatalf("retention = %d, want 1", got)
	}
	if _, err := os.Stat(oldPath); !os.IsNotExist(err) {
		t.Fatalf("old backup should have been pruned: %v", err)
	}
}
