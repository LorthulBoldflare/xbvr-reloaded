package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/xbapps/xbvr/pkg/common"
)

func init() { gin.SetMode(gin.TestMode) }

// runFilter dispatches a request through a bare engine whose only middleware
// is apiAuthMiddleware. Unmatched paths exercise the filter through gin's
// NoRoute chain (global middleware runs there), mirroring the previous
// go-restful container filter semantics.
func runFilter(t *testing.T, path string, withCreds bool) *httptest.ResponseRecorder {
	t.Helper()

	r := gin.New()
	r.Use(apiAuthMiddleware)

	req := httptest.NewRequest(http.MethodGet, path, nil)
	if withCreds {
		req.SetBasicAuth(common.EnvConfig.UIUsername, common.EnvConfig.UIPassword)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestAPIAuthBodyReadErrors(t *testing.T) {
	origNoAuth, origUser, origPass := common.EnvConfig.NoAPIAuth, common.EnvConfig.UIUsername, common.EnvConfig.UIPassword
	common.EnvConfig.NoAPIAuth = false
	common.EnvConfig.UIUsername = "admin"
	common.EnvConfig.UIPassword = "secret"
	t.Cleanup(func() {
		common.EnvConfig.NoAPIAuth, common.EnvConfig.UIUsername, common.EnvConfig.UIPassword = origNoAuth, origUser, origPass
	})

	t.Run("telemetry cap runs before authentication", func(t *testing.T) {
		r := gin.New()
		g := r.Group("/api/telemetry", telemetryBodyLimitMiddleware, apiAuthMiddleware)
		g.PUT("/playback/:session-id/:chunk-id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodPut, "/api/telemetry/playback/session/chunk", bytes.NewReader(make([]byte, telemetryPlaybackBodyLimit+1)))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected 413 before auth, got %d", rec.Code)
		}
	})

	t.Run("exact telemetry cap reaches handler", func(t *testing.T) {
		r := gin.New()
		g := r.Group("/api/telemetry", telemetryBodyLimitMiddleware, apiAuthMiddleware)
		g.PUT("/playback/:session-id/:chunk-id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodPut, "/api/telemetry/playback/session/chunk", bytes.NewReader(make([]byte, telemetryPlaybackBodyLimit)))
		req.SetBasicAuth(common.EnvConfig.UIUsername, common.EnvConfig.UIPassword)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("expected exact-size body to pass, got %d", rec.Code)
		}
	})

	t.Run("finalize uses its small fixed cap", func(t *testing.T) {
		r := gin.New()
		g := r.Group("/api/telemetry", telemetryBodyLimitMiddleware, apiAuthMiddleware)
		g.POST("/playback/:session-id/finalize", func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodPost, "/api/telemetry/playback/session/finalize", bytes.NewReader(make([]byte, telemetryFinalizeBodyLimit+1)))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("expected finalize 413 before auth, got %d", rec.Code)
		}
	})

	t.Run("other API bodies are not capped", func(t *testing.T) {
		r := gin.New()
		g := r.Group("/api", apiAuthMiddleware)
		g.POST("/large", func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodPost, "/api/large", bytes.NewReader(make([]byte, telemetryPlaybackBodyLimit+1)))
		req.SetBasicAuth(common.EnvConfig.UIUsername, common.EnvConfig.UIPassword)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("expected uncapped API body to pass, got %d", rec.Code)
		}
	})
}

func TestAPIAuthFilter(t *testing.T) {
	origUser, origPass, origNoAuth := common.EnvConfig.UIUsername, common.EnvConfig.UIPassword, common.EnvConfig.NoAPIAuth
	defer func() {
		common.EnvConfig.UIUsername, common.EnvConfig.UIPassword, common.EnvConfig.NoAPIAuth = origUser, origPass, origNoAuth
	}()

	common.EnvConfig.UIUsername = "admin"
	common.EnvConfig.UIPassword = "secret"
	common.EnvConfig.NoAPIAuth = false

	t.Run("rejects unauthenticated /api request", func(t *testing.T) {
		rec := runFilter(t, "/api/options/state", false)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
		if rec.Header().Get("WWW-Authenticate") == "" {
			t.Fatal("expected WWW-Authenticate challenge header")
		}
	})

	t.Run("accepts valid credentials", func(t *testing.T) {
		rec := runFilter(t, "/api/options/state", true)
		// 404 from the router is fine — auth passed, route simply not registered
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("expected auth to pass, got 401")
		}
	})

	t.Run("player endpoints unaffected", func(t *testing.T) {
		rec := runFilter(t, "/deovr", false)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("expected /deovr to bypass API auth, got 401")
		}
		rec = runFilter(t, "/heresphere", false)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("expected /heresphere to bypass API auth, got 401")
		}
	})

	t.Run("player media endpoints unaffected", func(t *testing.T) {
		// DeoVR/HereSphere stream video, funscripts and previews from
		// /api/dms/* and cannot send Authorization headers on those requests
		for _, path := range []string{"/api/dms/file/123", "/api/dms/file/123/script.funscript", "/api/dms/preview/45", "/api/dms/heatmap/67"} {
			rec := runFilter(t, path, false)
			if rec.Code == http.StatusUnauthorized {
				t.Fatalf("expected %s to bypass API auth, got 401", path)
			}
		}
	})

	t.Run("disabled when UI auth is off", func(t *testing.T) {
		common.EnvConfig.UIUsername = ""
		common.EnvConfig.UIPassword = ""
		defer func() { common.EnvConfig.UIUsername, common.EnvConfig.UIPassword = "admin", "secret" }()
		rec := runFilter(t, "/api/options/state", false)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("expected no auth when UI auth disabled, got 401")
		}
	})

	t.Run("disabled via XBVR_NO_API_AUTH", func(t *testing.T) {
		common.EnvConfig.NoAPIAuth = true
		defer func() { common.EnvConfig.NoAPIAuth = false }()
		rec := runFilter(t, "/api/options/state", false)
		if rec.Code == http.StatusUnauthorized {
			t.Fatalf("expected no auth with NoAPIAuth, got 401")
		}
	})

	t.Run("rejects wrong password", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/options/state", nil)
		req.SetBasicAuth("admin", "wrong")
		rec := httptest.NewRecorder()
		r := gin.New()
		r.Use(apiAuthMiddleware)
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})
}
