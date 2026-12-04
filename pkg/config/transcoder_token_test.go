package config

import (
	"context"
	"encoding/hex"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/xbapps/xbvr/pkg/models"
)

func setupTranscoderTokenDB(t *testing.T) {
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

func TestEnsureTranscoderToken(t *testing.T) {
	setupTranscoderTokenDB(t)
	orig := Config.Security.TranscoderToken
	t.Cleanup(func() { Config.Security.TranscoderToken = orig })

	Config.Security.TranscoderToken = ""
	tok, err := EnsureTranscoderToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if decoded, err := hex.DecodeString(tok); err != nil || len(decoded) != 32 {
		t.Fatalf("token %q want 64-char hex", tok)
	}
	if Config.Security.TranscoderToken != tok {
		t.Fatalf("config not updated")
	}

	again, err := EnsureTranscoderToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if again != tok {
		t.Fatalf("Ensure not idempotent: %q vs %q", again, tok)
	}
}

func TestRegenerateTranscoderToken(t *testing.T) {
	setupTranscoderTokenDB(t)
	orig := Config.Security.TranscoderToken
	t.Cleanup(func() { Config.Security.TranscoderToken = orig })

	before := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	Config.Security.TranscoderToken = before
	next, err := RegenerateTranscoderToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if next == "" {
		t.Fatal("empty regenerate")
	}
	if next == before {
		t.Fatal("token did not change")
	}
	if Config.Security.TranscoderToken != next {
		t.Fatal("config not updated on regenerate")
	}
}

func TestRedactSecretsMasksTranscoderToken(t *testing.T) {
	c := ObjectConfig{}
	c.Security.TranscoderToken = "secret-token-value"
	RedactSecrets(context.Background(), &c)
	if c.Security.TranscoderToken != RedactedSecret {
		t.Fatalf("got %q want %q", c.Security.TranscoderToken, RedactedSecret)
	}
}
