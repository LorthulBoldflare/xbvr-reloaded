package models

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type dbTestCtxKey struct{}

// TestGetDBReturnsContextClone pins the contract that GetDB/GetCommonDB return
// a per-call WithContext clone (never the raw pooled handle): the returned
// handle's Statement.Context must carry the caller's context, the pooled
// handle must not be mutated, and a second call with a different context must
// see its own value (no cross-request leakage). This is what lets the otelgorm
// spans nest under the caller's span instead of exporting orphaned roots.
func TestGetDBReturnsContextClone(t *testing.T) {
	raw, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	restore := SetCommonDBForTests(context.Background(), raw)
	defer restore()

	ctxA := context.WithValue(context.Background(), dbTestCtxKey{}, "a")
	ctxB := context.WithValue(context.Background(), dbTestCtxKey{}, "b")

	dbA, err := GetDB(ctxA)
	if err != nil {
		t.Fatal(err)
	}
	if got := dbA.Statement.Context.Value(dbTestCtxKey{}); got != "a" {
		t.Fatalf("GetDB(A).Statement.Context sentinel = %v, want 'a'", got)
	}

	// Pooled handle is untouched: no sentinel, background context.
	if got := raw.Statement.Context.Value(dbTestCtxKey{}); got != nil {
		t.Fatalf("pooled handle was mutated, carries sentinel %v", got)
	}

	// Different call, different context — no leakage between GetDB returns.
	dbB, err := GetDB(ctxB)
	if err != nil {
		t.Fatal(err)
	}
	if got := dbA.Statement.Context.Value(dbTestCtxKey{}); got != "a" {
		t.Fatalf("dbA sentinel changed to %v after second GetDB", got)
	}
	if got := dbB.Statement.Context.Value(dbTestCtxKey{}); got != "b" {
		t.Fatalf("GetDB(B).Statement.Context sentinel = %v, want 'b'", got)
	}
}
