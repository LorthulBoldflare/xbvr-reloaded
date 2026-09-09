package models

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/markphelps/optional"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestOldestCreationTime(t *testing.T) {
	epoch := time.Unix(0, 0)
	oldestTime := time.Date(2024, time.January, 2, 0, 0, 0, 0, time.UTC)
	newerTime := time.Date(2024, time.January, 3, 0, 0, 0, 0, time.UTC)

	files := []File{
		{Type: "video", CreatedTime: epoch, Volume: Volume{Type: "local"}},
		{Type: "video", CreatedTime: newerTime, Volume: Volume{Type: "local"}},
		{Type: "script", CreatedTime: oldestTime, Volume: Volume{Type: "local"}},
		{Type: "hsp", CreatedTime: time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC), Volume: Volume{Type: "local"}},
	}

	path := t.TempDir()
	filename := "file"
	if err := os.WriteFile(filepath.Join(path, filename), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	for i := range files {
		files[i].Path = path
		files[i].Filename = filename
	}

	if got := oldestCreationTime(context.Background(), files); !got.Equal(oldestTime) {
		t.Errorf("oldestCreationTime(context.Background(), ) = %v, want %v", got, oldestTime)
	}
}

func TestQueryScenesSortsByDuration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&Scene{}, &KV{}); err != nil {
		t.Fatal(err)
	}

	scenes := []Scene{
		{ID: 1, SceneID: "scene-1", Duration: 30},
		{ID: 2, SceneID: "scene-2", Duration: 0},
		{ID: 3, SceneID: "scene-3", Duration: 10},
		{ID: 4, SceneID: "scene-4", Duration: 30},
		{ID: 5, SceneID: "scene-5", Duration: -1},
	}
	for i := range scenes {
		if err := db.Create(&scenes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name string
		sort string
		want []uint
	}{
		{
			name: "shortest first",
			sort: "duration_asc",
			want: []uint{3, 1, 4, 2, 5},
		},
		{
			name: "longest first",
			sort: "duration_desc",
			want: []uint{1, 4, 3, 2, 5},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := RequestSceneList{Sort: optional.NewString(tt.sort)}
			_, tx := queryScenes(context.Background(), db, r)

			var got []uint
			if err := tx.Pluck("scenes.id", &got).Error; err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got IDs %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("got IDs %v, want %v", got, tt.want)
					break
				}
			}
		})
	}
}

// Regression test: re-scraping an existing scene whose scraped data contains
// timestamps must import them as cuepoints, replacing previous simple
// (track IS NULL) cuepoints while preserving HereSphere (track IS NOT NULL)
// cuepoints.
func TestSceneCreateUpdateFromExternalImportsCuepointsOnRescrape(t *testing.T) {
	setup := func(t *testing.T) (*gorm.DB, Scene) {
		db, err := gorm.Open(sqlite.Open(":memory:"))
		if err != nil {
			t.Fatal(err)
		}
		sqlDB, _ := db.DB()
		t.Cleanup(func() { sqlDB.Close() })

		if err := db.AutoMigrate(&Scene{}, &SceneCuepoint{}, &Tag{}, &Actor{}, &Site{}, &ExternalReference{}, &ExternalReferenceLink{}, &KV{}); err != nil {
			t.Fatal(err)
		}

		trackOne := uint(1)
		existing := Scene{SceneID: "slr-1", Title: "T"}
		if err := db.Create(&existing).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&SceneCuepoint{SceneID: existing.ID, Name: "Old", TimeStart: 1}).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&SceneCuepoint{SceneID: existing.ID, Name: "HSP", TimeStart: 2, Track: &trackOne}).Error; err != nil {
			t.Fatal(err)
		}
		return db, existing
	}

	getCuepoints := func(t *testing.T, db *gorm.DB, sceneID uint) []SceneCuepoint {
		var cuepoints []SceneCuepoint
		if err := db.Where("scene_id = ?", sceneID).Find(&cuepoints).Error; err != nil {
			t.Fatal(err)
		}
		return cuepoints
	}

	t.Run("timestamps replace simple cuepoints and preserve HSP cuepoints", func(t *testing.T) {
		db, existing := setup(t)

		// Title must match so SceneCreateUpdateFromExternal does not call
		// GetScriptFiles(), which uses the global DB handle.
		ext := ScrapedScene{
			SceneID:    "slr-1",
			Title:      "T",
			Timestamps: `[{"Intro":10},{"Cowgirl":120.5},{"Finale":"500:560"}]`,
		}
		if err := SceneCreateUpdateFromExternal(context.Background(), db, ext); err != nil {
			t.Fatal(err)
		}

		cuepoints := getCuepoints(t, db, existing.ID)
		if len(cuepoints) != 4 {
			t.Fatalf("expected 4 cuepoints after re-scrape, got %d: %+v", len(cuepoints), cuepoints)
		}

		byName := map[string]SceneCuepoint{}
		for _, cp := range cuepoints {
			byName[cp.Name] = cp
		}

		if _, found := byName["Old"]; found {
			t.Error("simple cuepoint 'Old' should have been replaced by scraped timestamps")
		}
		hsp, found := byName["HSP"]
		if !found {
			t.Fatal("HereSphere cuepoint 'HSP' should have been preserved")
		}
		if hsp.Track == nil || *hsp.Track != 1 {
			t.Errorf("HSP cuepoint track = %v, want 1", hsp.Track)
		}

		if cp := byName["Intro"]; cp.TimeStart != 10 || cp.TimeEnd != 0 || cp.Track != nil {
			t.Errorf("Intro cuepoint = %+v, want TimeStart=10 TimeEnd=0 Track=nil", cp)
		}
		if cp := byName["Cowgirl"]; cp.TimeStart != 120.5 || cp.Track != nil {
			t.Errorf("Cowgirl cuepoint = %+v, want TimeStart=120.5 Track=nil", cp)
		}
		if cp := byName["Finale"]; cp.TimeStart != 500 || cp.TimeEnd != 560 || cp.Track != nil {
			t.Errorf("Finale cuepoint = %+v, want TimeStart=500 TimeEnd=560 Track=nil", cp)
		}
	})

	t.Run("empty timestamps leave existing cuepoints untouched", func(t *testing.T) {
		db, existing := setup(t)

		ext := ScrapedScene{
			SceneID: "slr-1",
			Title:   "T",
		}
		if err := SceneCreateUpdateFromExternal(context.Background(), db, ext); err != nil {
			t.Fatal(err)
		}

		cuepoints := getCuepoints(t, db, existing.ID)
		if len(cuepoints) != 2 {
			t.Fatalf("expected 2 cuepoints to remain, got %d: %+v", len(cuepoints), cuepoints)
		}
	})
}

// The per-option availability badge counts are computed under the remaining
// (non-availability) filters. When an availability filter is active — the
// default "Available right now" view — the badge totals must still reflect the
// full library, not the filtered set. This guards against gorm v2's in-place
// chain mutation leaking the availability WHERE clauses from the final query
// into the pre-count query (queryScenes must Session-fork the two).
func TestQueryScenesAvailabilityCounts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&Scene{}, &KV{}); err != nil {
		t.Fatal(err)
	}

	scenes := []Scene{
		{ID: 1, SceneID: "scene-1", IsAvailable: true, IsAccessible: true},
		{ID: 2, SceneID: "scene-2", IsAvailable: true, IsAccessible: false},
		{ID: 3, SceneID: "scene-3", IsAvailable: false, IsAccessible: false},
		{ID: 4, SceneID: "scene-4", IsAvailable: true, IsAccessible: true, IsHidden: true},
		{ID: 5, SceneID: "scene-5", IsAvailable: true, IsAccessible: true},
	}
	for i := range scenes {
		if err := db.Create(&scenes[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Default UI request: "Available right now" (dlState available).
	r := RequestSceneList{
		DlState:      optional.NewString("available"),
		IsAvailable:  optional.NewBool(true),
		IsAccessible: optional.NewBool(true),
	}

	preCountTx, _ := queryScenes(context.Background(), db, r)

	var out ResponseSceneList
	preCountTx.Session(&gorm.Session{}).Where("is_hidden = ?", false).Count(&out.CountAny)
	preCountTx.Session(&gorm.Session{}).Where("is_available = ?", true).Where("is_accessible = ?", true).Where("is_hidden = ?", false).Count(&out.CountAvailable)
	preCountTx.Session(&gorm.Session{}).Where("is_available = ?", false).Where("is_hidden = ?", false).Count(&out.CountNotDownloaded)

	// CountAny excludes hidden (scene-4) but must NOT be reduced to the
	// availability-filtered set, so it stays 4 rather than 3.
	if out.CountAny != 4 {
		t.Errorf("CountAny = %d, want 4", out.CountAny)
	}
	if out.CountAvailable != 2 {
		t.Errorf("CountAvailable = %d, want 2 (scene-4 hidden is excluded)", out.CountAvailable)
	}
	if out.CountNotDownloaded != 1 {
		t.Errorf("CountNotDownloaded = %d, want 1", out.CountNotDownloaded)
	}
}
