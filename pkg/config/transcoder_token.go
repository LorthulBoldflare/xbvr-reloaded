package config

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
)

// randomTranscoderToken returns a 32-byte hex bearer token.
func randomTranscoderToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// EnsureTranscoderToken leaves a non-empty Security.TranscoderToken alone;
// otherwise it generates a random token, persists it, and returns it.
func EnsureTranscoderToken(ctx context.Context) (string, error) {
	if Config.Security.TranscoderToken != "" {
		return Config.Security.TranscoderToken, nil
	}
	tok, err := randomTranscoderToken()
	if err != nil {
		return "", fmt.Errorf("generate transcoder token: %w", err)
	}
	Config.Security.TranscoderToken = tok
	SaveConfig(ctx)
	slog.InfoContext(ctx, "Generated transcoder bearer token")
	return tok, nil
}

// RegenerateTranscoderToken overwrites Security.TranscoderToken with a new
// random value and persists it. Callers that manage a local transcoder child
// should kill it so AutoLaunch can respawn with the new env.
func RegenerateTranscoderToken(ctx context.Context) (string, error) {
	tok, err := randomTranscoderToken()
	if err != nil {
		return "", fmt.Errorf("regenerate transcoder token: %w", err)
	}
	Config.Security.TranscoderToken = tok
	SaveConfig(ctx)
	slog.InfoContext(ctx, "Regenerated transcoder bearer token")
	return tok, nil
}

// TranscoderToken returns the persisted bearer for /api/transcoder, generating
// one if empty. Panics are avoided: on generation failure the empty string is
// returned and the error is logged (middleware then 401s).
func TranscoderToken(ctx context.Context) string {
	tok, err := EnsureTranscoderToken(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Transcoder token unavailable", "error", err)
		return ""
	}
	return tok
}
