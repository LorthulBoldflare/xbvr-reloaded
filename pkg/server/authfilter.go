package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"log/slog"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/crypto/bcrypt"

	"github.com/xbapps/xbvr/pkg/authlog"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	. "github.com/xbapps/xbvr/pkg/otel"
)

// hasValidPlayerSession reports whether the request carries a valid
// player-session cookie — the stable credential-derived token minted by the
// /deovr and /heresphere auth filters (see config.PlayerSessionToken). It is
// accepted as an alternative to HTTP Basic Auth on the Web UI surfaces, so a
// native player login also unlocks the Web UI in the same browser. Always
// false when player auth is disabled.
func hasValidPlayerSession(ctx context.Context, r *http.Request) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.hasValidPlayerSession")
	defer span.End()
	token := config.PlayerSessionToken(ctx)
	if token == "" {
		return false
	}
	c, err := r.Cookie(config.PlayerSessionCookieName)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(c.Value), []byte(token)) == 1
}

// apiAuthFilter enforces HTTP Basic Auth on all /api/* routes whenever UI
// auth is enabled (UI_USERNAME/UI_PASSWORD set). A valid player-session
// cookie (minted by a native DeoVR/HereSphere login) is accepted as an
// alternative credential. Player endpoints (/deovr, /heresphere) are rooted
// outside /api and keep their own auth toggles.
// /api/dms/* is exempt: it is the media surface the players stream from
// (video, funscripts, previews), and neither DeoVR nor HereSphere can send
// Authorization headers on those requests.
// Set XBVR_NO_API_AUTH=1 to disable API-scoped authentication.
// apiAuthMiddleware is the gin form of the previous go-restful container
// filter; the auth rules are unchanged.
func apiAuthMiddleware(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.apiAuthMiddleware")
	defer span.End()
	if !strings.HasPrefix(c.Request.URL.Path, "/api/") {
		c.Next()
		return
	}

	if strings.HasPrefix(c.Request.URL.Path, "/api/dms/") {
		// Exempt media surface. Bodies are binary streams, but the entry
		// still records any authentication data the player happens to send —
		// this tells us whether cookie auth could be required on this
		// surface in the future.
		e := authlog.Start(ctx, "dms", c.Request, nil)
		e.Note("exempt from auth")
		markPresented(ctx, e, c.Request)
		e.Done()
		c.Next()
		return
	}

	if !common.IsUIAuthEnabled(ctx) || common.EnvConfig.NoAPIAuth {
		e := authlog.Start(ctx, "api", c.Request, nil)
		e.Note("auth disabled")
		markPresented(ctx, e, c.Request)
		e.Done()
		c.Next()
		return
	}

	// Buffer the raw body for the auth log and restore it for downstream
	// consumers.
	var rawBody []byte
	if c.Request.Body != nil && c.Request.Body != http.NoBody {
		var err error
		rawBody, err = io.ReadAll(c.Request.Body)
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				span.SetAttributes(
					attribute.Bool("telemetry.raw.complete", false),
					attribute.String("telemetry.rejection.reason", "body_too_large"),
				)
				c.AbortWithStatus(http.StatusRequestEntityTooLarge)
				return
			}
			slog.WarnContext(ctx, "Failed to read API request body", "path", c.Request.URL.Path, "error", err)
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
	}
	logBody := rawBody
	if strings.HasPrefix(c.Request.URL.Path, "/api/telemetry/playback") {
		logBody = nil
	}
	e := authlog.Start(ctx, "api", c.Request, logBody)
	if logBody == nil && len(rawBody) > 0 {
		digest := sha256.Sum256(rawBody)
		e.Note("telemetry body omitted; bytes=%d sha256=%x", len(rawBody), digest)
	}
	defer e.Done()
	markPresented(ctx, e, c.Request)

	// DeoVR deeplinks: DeoVR fetches /api/deovr/<scene-id>.json via a plain
	// GET and can present neither Basic credentials nor (reliably) the
	// player-session cookie, so the deep link carries a per-scene ?token=
	// derived from the player credentials and the scene ID. A match
	// authenticates exactly that one scene JSON; anything else falls through
	// to the normal Basic/cookie chain (which keeps the link working for the
	// owner in an authenticated browser session).
	if sceneID, ok := deoVRDeeplinkSceneID(ctx, c.Request.URL.Path); ok {
		if want := config.DeoVRDeeplinkToken(ctx, sceneID); want != "" {
			if got := c.Request.URL.Query().Get("token"); got != "" {
				if subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
					e.AuthMethod = "deeplink-token"
					e.AuthResult = "accepted"
					c.Next()
					return
				}
				e.Note("invalid deeplink token presented")
			}
		}
	}

	// CSRF note for the cookie path: unlike Basic Auth credentials, cookies
	// are attached by the browser to cross-site requests. Players are
	// non-standard browsers whose Origin headers cannot be relied upon, so
	// a mismatch is logged but the request is allowed. SameSite=Lax on the
	// cookie remains the effective layer in standard browsers.
	if isMutatingMethod(ctx, c.Request.Method) && !browserOriginMatchesHost(ctx, c.Request) {
		slog.WarnContext(ctx, "mutating API request with non-matching Origin — allowing (non-standard browser)",
			"method", c.Request.Method, "path", c.Request.URL.Path, "origin", c.Request.Header.Get("Origin"), "host", c.Request.Host)
		e.Note("origin mismatch on mutating request (allowed): Origin %q vs Host %q",
			c.Request.Header.Get("Origin"), c.Request.Host)
	}

	if hasValidPlayerSession(ctx, c.Request) {
		e.AuthMethod = "cookie"
		e.AuthResult = "accepted"
		c.Next()
		return
	}

	user, password, ok := c.Request.BasicAuth()
	basicUI := ok && user == common.EnvConfig.UIUsername && checkUIPassword(ctx, password)
	basicPlayer := !basicUI && checkPlayerBasicAuth(ctx, user, password)
	switch {
	case !ok:
		e.AuthMethod = "none"
		e.AuthResult = "denied"
	case basicUI:
		e.AuthMethod = "basic-ui"
		e.AuthUser = user
		e.AuthResult = "success"
	case basicPlayer:
		e.AuthMethod = "basic-player"
		e.AuthUser = user
		e.AuthResult = "success"
	default:
		e.AuthMethod = "basic"
		e.AuthUser = user
		e.AuthResult = "failed"
	}
	if !basicUI && !basicPlayer {
		c.Header("WWW-Authenticate", `Basic realm="default"`)
		c.Abort()
		c.String(http.StatusUnauthorized, "401: Unauthorized")
		return
	}
	if basicPlayer {
		// Mint the player-session cookie so subsequent requests from this
		// browser authenticate without the Basic prompt.
		setPlayerSessionCookie(ctx, e, c.Writer)
	}

	c.Next()
}

// deoVRDeeplinkSceneID extracts the numeric scene ID from a DeoVR deeplink
// JSON path (/api/deovr/<scene-id>.json). Returns ok=false for any other path
// or a malformed segment — those fall through to the normal auth chain.
func deoVRDeeplinkSceneID(ctx context.Context, path string) (uint, bool) {
	ctx, span := XBVRTrace.Start(ctx, "server.deoVRDeeplinkSceneID")
	defer span.End()
	if !strings.HasPrefix(path, "/api/deovr/") {
		return 0, false
	}
	segment := strings.TrimPrefix(path, "/api/deovr/")
	if !strings.HasSuffix(segment, ".json") {
		return 0, false
	}
	id, err := strconv.ParseUint(strings.TrimSuffix(segment, ".json"), 10, 64)
	if err != nil {
		return 0, false
	}
	return uint(id), true
}

// checkPlayerBasicAuth reports whether the given Basic credentials match the
// configured DeoVR/HereSphere player credential pair (verified against the
// stored bcrypt hash). Always false when player auth is disabled.
func checkPlayerBasicAuth(ctx context.Context, user, password string) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.checkPlayerBasicAuth")
	defer span.End()
	if user == "" || !config.PlayerAuthEnabled(ctx) || user != config.Config.Interfaces.DeoVR.Username {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(config.Config.Interfaces.DeoVR.Password), []byte(password)) == nil
}

// setPlayerSessionCookie mints the player-session cookie on a plain
// http.ResponseWriter (Web UI surfaces) and marks the auth log entry.
func setPlayerSessionCookie(ctx context.Context, e *authlog.Entry, w http.ResponseWriter) {
	ctx, span := XBVRTrace.Start(ctx, "server.setPlayerSessionCookie")
	defer span.End()
	cookie := config.PlayerSessionCookie(ctx)
	if cookie == nil {
		return
	}
	http.SetCookie(w, cookie)
	e.CookieMinted = true
}

// markPresented records any authentication material the request carries
// (regardless of whether it will be accepted) on the auth log entry — used
// to learn whether players could authenticate on surfaces where auth is not
// (currently) required.
func markPresented(ctx context.Context, e *authlog.Entry, r *http.Request) {
	ctx, span := XBVRTrace.Start(ctx, "server.markPresented")
	defer span.End()
	if user, _, ok := r.BasicAuth(); ok {
		e.PresentedBasicUser = user
	}
	if _, err := r.Cookie(config.PlayerSessionCookieName); err == nil {
		if hasValidPlayerSession(ctx, r) {
			e.PresentedPlayerCookie = "valid"
		} else {
			e.PresentedPlayerCookie = "invalid"
		}
	}
}

func isMutatingMethod(ctx context.Context, method string) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.isMutatingMethod")
	defer span.End()
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// checkUIPassword compares against a cached bcrypt hash of the configured
// password — hashing on every request (previous behavior) costs ~60-250ms of
// CPU per API call. The cache is keyed on the configured password so config
// changes (and tests) take effect immediately.
var cachedUIAuth struct {
	sync.Mutex
	password string
	hash     []byte
}

func checkUIPassword(ctx context.Context, password string) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.checkUIPassword")
	defer span.End()
	cachedUIAuth.Lock()
	if cachedUIAuth.password != common.EnvConfig.UIPassword {
		hash, err := bcrypt.GenerateFromPassword([]byte(common.EnvConfig.UIPassword), bcrypt.DefaultCost)
		if err != nil {
			cachedUIAuth.Unlock()
			return false
		}
		cachedUIAuth.password = common.EnvConfig.UIPassword
		cachedUIAuth.hash = hash
	}
	hash := cachedUIAuth.hash
	cachedUIAuth.Unlock()

	return bcrypt.CompareHashAndPassword(hash, []byte(password)) == nil
}

// browserOriginMatchesHost is the same-origin rule used by the CSRF check in
// apiAuthFilter: requests carrying an Origin header (i.e. initiated by a web
// page) must be same-origin with the XBVR UI — the Origin host must equal the
// request Host. Requests without an Origin header (non-browser clients) are
// allowed.
func browserOriginMatchesHost(ctx context.Context, req *http.Request) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.browserOriginMatchesHost")
	defer span.End()
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, req.Host)
}
