package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
)

func TestBackupSQLiteCreateListDelete(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()

	if err := db.Exec("CREATE TABLE t (id integer)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO t VALUES (1)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO t VALUES (2)").Error; err != nil {
		t.Fatal(err)
	}

	restore := models.SetCommonDBForTests(context.Background(), db)
	defer restore()

	ctx := context.Background()

	info, err := Create(ctx)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if info.Name == "" || info.Size == 0 {
		t.Fatalf("unexpected backup info: %+v", info)
	}

	// The backup must be a real, readable database containing the data.
	bdb, err := gorm.Open(sqlite.Open(fileOf(info.Name)))
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer func() {
		s, _ := bdb.DB()
		if s != nil {
			s.Close()
		}
	}()
	var n int64
	if err := bdb.Raw("SELECT count(*) FROM t").Scan(&n).Error; err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if n != 2 {
		t.Errorf("backup has %d rows, want 2", n)
	}

	// It must appear in the list.
	list, err := List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, b := range list {
		if b.Name == info.Name {
			found = true
		}
	}
	if !found {
		t.Errorf("backup %q not listed", info.Name)
	}

	// Dangerous names must be rejected.
	if err := Delete(ctx, "../../etc/passwd"); err == nil {
		t.Error("Delete accepted a path-traversal name")
	}

	// Delete removes it.
	if err := Delete(ctx, info.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(fileOf(info.Name)); !os.IsNotExist(err) {
		t.Errorf("backup still present after delete: %v", err)
	}
}

func TestCleanupRemovesExpiredBackupsOnly(t *testing.T) {
	prevDir := common.BackupDir
	common.BackupDir = t.TempDir()
	t.Cleanup(func() { common.BackupDir = prevDir })

	oldTime := time.Now().Add(-8 * 24 * time.Hour)
	recentTime := time.Now().Add(-1 * time.Hour)
	writeAged := func(name string, at time.Time) string {
		t.Helper()
		path := filepath.Join(common.BackupDir, name)
		if err := os.WriteFile(path, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
		return path
	}

	oldBackup := writeAged("xbvr-backup-20200101T000000Z.db", oldTime)
	oldSQL := writeAged("xbvr-backup-20200102T000000Z.sql", oldTime)
	recentBackup := writeAged("xbvr-backup-20261218T000000Z.db", recentTime)
	// Files not matching the backup naming pattern must never be removed.
	unrelated := writeAged("notes.txt", oldTime)

	n, err := Cleanup(context.Background(), 7)
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if n != 2 {
		t.Fatalf("removed %d backups, want 2", n)
	}
	for _, gone := range []string{oldBackup, oldSQL} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expired backup still present: %s", gone)
		}
	}
	for _, kept := range []string{recentBackup, unrelated} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("file should be kept: %s (%v)", kept, err)
		}
	}

	// 0 (Never) disables cleanup.
	stillOld := writeAged("xbvr-backup-20190101T000000Z.db", oldTime)
	n, err = Cleanup(context.Background(), 0)
	if err != nil || n != 0 {
		t.Fatalf("Cleanup(0) = %d, %v; want 0, nil", n, err)
	}
	if _, err := os.Stat(stillOld); err != nil {
		t.Errorf("Cleanup(0) removed a file: %v", err)
	}
}

func TestIsValidRetentionDays(t *testing.T) {
	for _, d := range RetentionPeriods {
		if !IsValidRetentionDays(d) {
			t.Errorf("%d should be valid", d)
		}
	}
	for _, d := range []int{-1, 2, 5, 365} {
		if IsValidRetentionDays(d) {
			t.Errorf("%d should be invalid", d)
		}
	}
}
