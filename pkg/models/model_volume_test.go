package models

import (
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Volume exposes file_count/unmatched_count/total_size as computed raw-SQL
// columns (api.ConfigResource.listStorage); they must be scannable via
// gorm:"->" without AutoMigrate creating physical columns for them.
func TestVolumeComputedColumns(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&Volume{}, &File{}); err != nil {
		t.Fatal(err)
	}

	for _, col := range []string{"file_count", "unmatched_count", "total_size"} {
		var n int64
		if err := db.Raw("SELECT count(*) FROM pragma_table_info('volumes') WHERE name = ?", col).Row().Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("volumes.%s must not exist as a physical column", col)
		}
	}

	vol := Volume{Type: "local", Path: "/data"}
	if err := db.Create(&vol).Error; err != nil {
		t.Fatal(err)
	}
	if vol.ID == 0 {
		t.Fatal("volume ID not set after create")
	}

	files := []File{
		{VolumeID: vol.ID, SceneID: 1, Filename: "a.mp4", Size: 100},
		{VolumeID: vol.ID, SceneID: 1, Filename: "a.funscript", Size: 10},
		{VolumeID: vol.ID, Filename: "unmatched.mp4", Size: 200},
	}
	for i := range files {
		if err := db.Create(&files[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	// Plain Find must keep working (SELECT *) despite the extra DBNames.
	var plain []Volume
	if err := db.Find(&plain).Error; err != nil {
		t.Fatalf("plain Find on volumes failed: %v", err)
	}
	if len(plain) != 1 {
		t.Fatalf("got %d volumes, want 1", len(plain))
	}

	// The same raw query the storage options endpoint runs must populate the
	// computed fields.
	var volOut []Volume
	if err := db.Raw(`select id, path, last_scan,is_available, is_enabled, type,
       	(select count(*) from files where files.volume_id = volumes.id) as file_count,
		(select count(*) from files where files.volume_id = volumes.id and files.scene_id = 0) as unmatched_count,
       	(select sum(files.size) from files where files.volume_id = volumes.id) as total_size
		from volumes order by last_scan desc;`).Scan(&volOut).Error; err != nil {
		t.Fatal(err)
	}
	if len(volOut) != 1 {
		t.Fatalf("got %d volumes, want 1", len(volOut))
	}
	got := volOut[0]
	if got.FileCount != 3 {
		t.Errorf("file_count = %d, want 3", got.FileCount)
	}
	if got.UnmatchedCount != 1 {
		t.Errorf("unmatched_count = %d, want 1", got.UnmatchedCount)
	}
	if got.TotalSize != 310 {
		t.Errorf("total_size = %d, want 310", got.TotalSize)
	}

	// A volume with no files gets NULLs for count/sum, which must scan as 0.
	empty := Volume{Type: "local", Path: "/empty"}
	if err := db.Create(&empty).Error; err != nil {
		t.Fatal(err)
	}
	var volOut2 []Volume
	if err := db.Raw(`select id,
       	(select count(*) from files where files.volume_id = volumes.id) as file_count,
       	(select sum(files.size) from files where files.volume_id = volumes.id) as total_size
		from volumes where id = ?;`, empty.ID).Scan(&volOut2).Error; err != nil {
		t.Fatal(err)
	}
	if len(volOut2) != 1 || volOut2[0].FileCount != 0 || volOut2[0].TotalSize != 0 {
		t.Fatalf("empty volume = %+v, want zeroed computed fields", volOut2)
	}
}
