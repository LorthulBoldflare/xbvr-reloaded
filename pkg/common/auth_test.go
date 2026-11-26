package common

import (
	"context"

	"encoding/hex"
	"testing"
)

func TestMCPToken(t *testing.T) {
	origUser, origPass := EnvConfig.UIUsername, EnvConfig.UIPassword
	defer func() { EnvConfig.UIUsername, EnvConfig.UIPassword = origUser, origPass }()

	t.Run("empty when UI auth disabled", func(t *testing.T) {
		EnvConfig.UIUsername, EnvConfig.UIPassword = "", ""
		if got := MCPToken(context.Background()); got != "" {
			t.Fatalf("MCPToken(context.Background()) = %q, want empty", got)
		}
		EnvConfig.UIUsername, EnvConfig.UIPassword = "UserA", ""
		if got := MCPToken(context.Background()); got != "" {
			t.Fatalf("MCPToken(context.Background()) = %q, want empty", got)
		}
	})

	EnvConfig.UIUsername, EnvConfig.UIPassword = "UserA", "Password123"

	t.Run("deterministic and well-formed", func(t *testing.T) {
		token := MCPToken(context.Background())
		if token != MCPToken(context.Background()) {
			t.Fatal("MCPToken(context.Background()) not deterministic")
		}
		decoded, err := hex.DecodeString(token)
		if err != nil || len(decoded) != 32 {
			t.Fatalf("MCPToken(context.Background()) = %q, want 64-char hex (32 bytes)", token)
		}
	})

	t.Run("is not the raw credentials", func(t *testing.T) {
		if MCPToken(context.Background()) == EnvConfig.UIUsername+EnvConfig.UIPassword {
			t.Fatal("MCPToken(context.Background()) must not equal the concatenated credentials")
		}
	})

	t.Run("rotates with password", func(t *testing.T) {
		before := MCPToken(context.Background())
		EnvConfig.UIPassword = "OtherPassword"
		defer func() { EnvConfig.UIPassword = "Password123" }()
		if MCPToken(context.Background()) == before {
			t.Fatal("MCPToken(context.Background()) did not change after password change")
		}
	})

	t.Run("transcoder token is distinct", func(t *testing.T) {
		if TranscoderToken(context.Background()) == "" {
			t.Fatal("TranscoderToken empty while UI auth is enabled")
		}
		if TranscoderToken(context.Background()) == MCPToken(context.Background()) {
			t.Fatal("TranscoderToken must not equal MCPToken")
		}
	})

	t.Run("rotates with username", func(t *testing.T) {
		before := MCPToken(context.Background())
		EnvConfig.UIUsername = "UserB"
		defer func() { EnvConfig.UIUsername = "UserA" }()
		if MCPToken(context.Background()) == before {
			t.Fatal("MCPToken(context.Background()) did not change after username change")
		}
	})
}
