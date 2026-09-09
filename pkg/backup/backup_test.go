package backup

import (
	"context"
	"os"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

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
