package config

import (
	"context"
	"testing"
)

func TestMigrationStateProgressAndCompletion(t *testing.T) {
	originalState := State
	t.Cleanup(func() { State = originalState })

	UpdateMigrationStatus(context.Background(), "0088-indexes", 4, 10, "Adding indexes")
	if !State.Migration.IsRunning {
		t.Error("IsRunning should be true during migration")
	}
	if State.Migration.Current != "0088-indexes" || State.Migration.Progress != 4 || State.Migration.Total != 10 || State.Migration.Message != "Adding indexes" {
		t.Fatalf("unexpected progress state: %+v", State.Migration)
	}

	CompleteMigration(context.Background())
	if State.Migration.IsRunning {
		t.Error("IsRunning should be false after completion")
	}
	if State.Migration.Current != "" || State.Migration.Progress != 0 || State.Migration.Total != 0 || State.Migration.Message != "" {
		t.Fatalf("unexpected completion state: %+v", State.Migration)
	}
}
