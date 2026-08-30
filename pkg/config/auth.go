package config

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
)

// PlayerSessionCookieName carries the stable credential-derived token
// (PlayerSessionToken) from a successful native player login to the Web UI
// surfaces (/ui/, /api/*, /ws/), where it is accepted as an alternative to
// HTTP Basic Auth.
const PlayerSessionCookieName = "xbvr_player_session"

// PlayerAuthEnabled reports whether the DeoVR/HereSphere player endpoints
// require authentication. Both players share the Interfaces.DeoVR credential
// pair; this mirrors the check the player API filters perform.
func PlayerAuthEnabled(ctx context.Context) bool {
	return Config.Interfaces.DeoVR.AuthEnabled &&
		Config.Interfaces.DeoVR.Username != "" &&
		Config.Interfaces.DeoVR.Password != ""
}

// PlayerSessionToken derives the stable session token that lets a successful
// native player login (DeoVR/HereSphere) also authenticate Web UI requests
// via cookie. Keyed by the stored bcrypt password hash, it is stable across
// restarts, rotates automatically when either credential changes, and reveals
// neither the password nor (beyond the config file itself) the hash. Returns
// "" when player auth is disabled. There is deliberately no expiry or
// revocation: rotating the player password is the revocation mechanism.
func PlayerSessionToken(ctx context.Context) string {
	if !PlayerAuthEnabled(ctx) {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(Config.Interfaces.DeoVR.Password))
	mac.Write([]byte("xbvr-player-ui:" + Config.Interfaces.DeoVR.Username))
	return hex.EncodeToString(mac.Sum(nil))
}

// DeoVRDeeplinkToken derives the per-scene token carried as ?token= on DeoVR
// deeplink JSON URLs (/api/deovr/<scene-id>.json). DeoVR fetches those URLs
// via plain GET and cannot present Basic credentials or reliably send the
// session cookie, so the token is the credential. Same derivation shape as
// PlayerSessionToken — keyed by the stored bcrypt password hash, stable
// across restarts, rotating when either credential changes — but
// domain-separated ("xbvr-deovr-deeplink") and scene-scoped: a leaked
// deeplink URL grants exactly one scene's metadata JSON and is neither
// replayable against another scene nor usable as the full-UI session token.
// Returns "" when player auth is disabled; revocation = changing the player
// password.
func DeoVRDeeplinkToken(ctx context.Context, sceneID uint) string {
	if !PlayerAuthEnabled(ctx) {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(Config.Interfaces.DeoVR.Password))
	mac.Write([]byte("xbvr-deovr-deeplink:" + Config.Interfaces.DeoVR.Username + ":" + strconv.FormatUint(uint64(sceneID), 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

// PlayerSessionCookie builds the session cookie carrying PlayerSessionToken,
// or nil when player auth is disabled. Shared by the player API filters and
// the Web UI surfaces so the cookie is identical regardless of minting site.
// HttpOnly is deliberate: no client-side code reads the cookie, and the
// stable non-expiring token must not be exfiltratable via XSS. No Secure
// attribute — XBVR serves plain HTTP.
func PlayerSessionCookie(ctx context.Context) *http.Cookie {
	token := PlayerSessionToken(ctx)
	if token == "" {
		return nil
	}
	return &http.Cookie{
		Name:     PlayerSessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   30 * 24 * 60 * 60, // 30 days
	}
}
