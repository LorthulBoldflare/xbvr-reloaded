package migrations

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// newRunnerDB returns an in-memory DB with the migrations table and a run_log
// table that each fake migration appends its own ID to, so execution order and
// once-only semantics can be asserted.
func newRunnerDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Exec("CREATE TABLE migrations (id VARCHAR(255) PRIMARY KEY)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE run_log (id VARCHAR(255), seq INTEGER)").Error; err != nil {
		t.Fatal(err)
	}
	return db
}

// fakeStep builds a migration entry whose body records its execution sequence.
func fakeStep(seq *int, id string) migrationEntry {
	return migrationEntry{
		ID: id,
		Migrate: func(tx *gorm.DB) error {
			*seq++
			return tx.Exec("INSERT INTO run_log (id, seq) VALUES (?, ?)", id, *seq).Error
		},
	}
}

// runLog returns id -> seq for executed fake migrations.
func runLog(t *testing.T, db *gorm.DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	rows, err := db.Raw("SELECT id, seq FROM run_log").Rows()
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var seq int
		if err := rows.Scan(&id, &seq); err != nil {
			t.Fatal(err)
		}
		out[id] = seq
	}
	return out
}

func applied(t *testing.T, db *gorm.DB, id string) bool {
	t.Helper()
	var n int
	if err := db.Raw("SELECT count(*) FROM migrations WHERE id = ?", id).Row().Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// migrateLedger must behave like gormigrate: skip already-applied IDs, run the
// remaining ones in declaration order (recording each on success), honour a
// migrateTo target inclusively, tolerate unknown leftover ledger rows, and be a
// no-op when everything is already applied.
func TestMigrateLedger(t *testing.T) {
	seq := 0
	steps := []migrationEntry{
		fakeStep(&seq, "m1"),
		fakeStep(&seq, "m2"),
		fakeStep(&seq, "m3"),
	}

	ctx := context.Background()

	// Unknown leftover row (e.g. a schema-only migration removed from the list)
	// must be ignored, not treated as an error (mirrors gormigrate's default
	// ValidateUnknownMigrations=false).
	db := newRunnerDB(t)
	if err := db.Exec("INSERT INTO migrations (id) VALUES (?)", "gone").Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateLedger(ctx, db, "", steps); err != nil {
		t.Fatalf("migrateLedger: %v", err)
	}
	got := runLog(t, db)
	for _, id := range []string{"m1", "m2", "m3"} {
		if !applied(t, db, id) {
			t.Errorf("migration %s should have been recorded", id)
		}
		if _, ok := got[id]; !ok {
			t.Errorf("migration %s should have run", id)
		}
	}
	// execution order preserved
	if !(got["m1"] == 1 && got["m2"] == 2 && got["m3"] == 3) {
		t.Errorf("execution order wrong: %v", got)
	}

	// Idempotent: second full run applies nothing.
	if err := migrateLedger(ctx, db, "", steps); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if n := len(runLog(t, db)); n != 3 {
		t.Errorf("expected no re-runs, got %d executions", n)
	}

	// migrateTo inclusive stop: pre-applied m1; target m2 runs m2 only and not m3.
	db2 := newRunnerDB(t)
	if err := db2.Exec("INSERT INTO migrations (id) VALUES (?)", "m1").Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateLedger(ctx, db2, "m2", steps); err != nil {
		t.Fatalf("migrateTo: %v", err)
	}
	if n := len(runLog(t, db2)); n != 1 {
		t.Errorf("migrateTo(m2) should run exactly m2, ran %d", n)
	}
	if _, ok := runLog(t, db2)["m2"]; !ok {
		t.Error("migrateTo(m2) did not run m2")
	}
	if applied(t, db2, "m3") {
		t.Error("migrateTo(m2) must not run migrations beyond the target")
	}
}
