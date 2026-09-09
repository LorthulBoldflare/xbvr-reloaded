package models

import (
	"context"
	"testing"

	"github.com/markphelps/optional"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestQueryActorsJumpTo(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	defer sqlDB.Close()

	if err := db.AutoMigrate(&Actor{}, &Scene{}); err != nil {
		t.Fatal(err)
	}

	actors := []Actor{
		{ID: 1, Name: "alice"},
		{ID: 2, Name: "bob"},
		{ID: 3, Name: "carol"},
	}
	for i := range actors {
		if err := db.Create(&actors[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	restore := SetCommonDBForTests(context.Background(), db)
	defer restore()

	// With a page size of 1, jumping to "carol" must offset the page and —
	// critically — the ID pluck must not inherit the JumpTo block's
	// "distinct actors.name" select (gorm v2 chains mutate in place; that
	// pollution made the pluck fail and the page come back empty).
	r := RequestActorList{JumpTo: optional.NewString("carol"), Limit: optional.NewInt(1)}
	out := QueryActors(context.Background(), r, false)

	if out.Results != 3 {
		t.Errorf("Results = %d, want 3", out.Results)
	}
	if out.Offset != 1 {
		t.Errorf("Offset = %d, want 1", out.Offset)
	}
	if len(out.Actors) != 1 || out.Actors[0].ID != 2 {
		t.Errorf("got actors %v, want page at offset 1 (bob)", out.Actors)
	}
}
