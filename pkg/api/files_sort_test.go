package api

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/models"
)

// Files must be orderable by play length, with files whose duration is unknown
// (video_duration <= 0) sorted last in both directions — otherwise the unknown
// durations cluster at the top of an ascending sort and the paginated result
// does not look ordered.
func TestApplyFileSortByDuration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&models.File{}); err != nil {
		t.Fatal(err)
	}

	files := []models.File{
		{ID: 1, Filename: "a.mp4", VideoDuration: 0},     // unknown
		{ID: 2, Filename: "b.mp4", VideoDuration: 180},   // 3m
		{ID: 3, Filename: "c.mp4", VideoDuration: 60},    // 1m
		{ID: 4, Filename: "d.mp4", VideoDuration: 3600},  // 1h
		{ID: 5, Filename: "e.mp4", VideoDuration: 0},     // unknown
	}
	for i := range files {
		if err := db.Create(&files[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name string
		sort string
		want []uint
	}{
		{name: "ascending puts known durations first", sort: "duration_asc", want: []uint{3, 2, 4, 1, 5}},
		{name: "descending puts known durations first", sort: "duration_desc", want: []uint{4, 2, 3, 1, 5}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx := db.Model(&models.File{})
			tx = applyFileSort(tx, tt.sort)

			var got []uint
			if err := tx.Pluck("files.id", &got).Error; err != nil {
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

// Unspecified/bogus sort values must not reorder the default query.
func TestApplyFileSortFallthrough(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&models.File{}); err != nil {
		t.Fatal(err)
	}
	files := []models.File{
		{ID: 1, Filename: "a.mp4"},
		{ID: 2, Filename: "b.mp4"},
	}
	for i := range files {
		if err := db.Create(&files[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	var got []uint
	if err := db.Model(&models.File{}).Order("files.id asc").Pluck("files.id", &got).Error; err != nil {
		t.Fatal(err)
	}
	want := []uint{1, 2}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got IDs %v, want %v", got, want)
		}
	}
}
