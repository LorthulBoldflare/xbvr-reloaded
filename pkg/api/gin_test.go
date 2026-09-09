package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

func stubOK(c *gin.Context) { c.Status(http.StatusOK) }

// RR must register both slash forms of every route (restful compatibility):
// /x and /x/ are served directly with no client-visible redirect.
func TestRRDualSlashRegistration(t *testing.T) {
	r := gin.New()
	r.RedirectTrailingSlash = false
	rr := RR{r.Group("/x")}
	rr.GET("/list", stubOK)
	rr.POST("/list", stubOK)
	rr.PUT("/item/:id", stubOK)
	rr.DELETE("/item/:id", stubOK)

	for _, m := range []string{http.MethodGet, http.MethodPost} {
		for _, p := range []string{"/x/list", "/x/list/"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(m, p, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: expected 200, got %d", m, p, rec.Code)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Fatalf("%s %s: expected no redirect, got Location %q", m, p, loc)
			}
		}
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		for _, p := range []string{"/x/item/1", "/x/item/1/"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(m, p, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: expected 200, got %d", m, p, rec.Code)
			}
		}
	}
}

// Group-root routes ("") serve both the bare group path and its slash form —
// this is what /api/playlist, /api/backup and /deovr rely on.
func TestRRGroupRootDualSlash(t *testing.T) {
	r := gin.New()
	r.RedirectTrailingSlash = false
	rr := RR{r.Group("/api/playlist")}
	rr.GET("", stubOK)
	rr.POST("", stubOK)

	for _, m := range []string{http.MethodGet, http.MethodPost} {
		for _, p := range []string{"/api/playlist", "/api/playlist/"} {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(m, p, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s %s: expected 200, got %d", m, p, rec.Code)
			}
		}
	}
}

// Catch-all routes are exempt from dual registration (gin panics when a
// catch-all's parent gains a "/" child) and already match the parent's
// trailing-slash form — this mirrors the /api/dms/file/:file-id wiring.
func TestRRCatchAllSibling(t *testing.T) {
	r := gin.New()
	r.RedirectTrailingSlash = false
	g := r.Group("/api/dms")
	g.GET("/file/:file-id", stubOK)
	g.GET("/file/:file-id/*rest", stubOK)

	for _, p := range []string{"/api/dms/file/1", "/api/dms/file/1/", "/api/dms/file/1/a/b.mp4"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: expected 200, got %d", p, rec.Code)
		}
	}
}

// HandleMethodNotAllowed=true gives the 405 parity the go-restful stack had.
func TestMethodNotAllowedParity(t *testing.T) {
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.HandleMethodNotAllowed = true
	rr := RR{r.Group("/api/scene")}
	rr.GET("/filters", stubOK)

	for _, m := range []string{http.MethodHead, http.MethodDelete} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(m, "/api/scene/filters", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /api/scene/filters: expected 405, got %d", m, rec.Code)
		}
	}
}
