package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// corsWrapper must replicate the rs/cors Default() wire behaviour observed on
// production before the migration.
func TestCORSWrapper(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := corsWrapper(next)

	t.Run("no origin passes through untouched", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/scene/filters", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("expected no CORS headers without Origin")
		}
	})

	t.Run("simple request with origin gets allow-origin star", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/scene/filters", nil)
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
		}
	})

	t.Run("preflight for simple method allowed", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/api/scene/list", nil)
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Access-Control-Request-Method", "POST")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("expected 204, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
		}
		if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "POST" {
			t.Fatalf("Access-Control-Allow-Methods = %q, want POST", got)
		}
	})

	t.Run("preflight for non-simple method silently denied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/api/scene/delete", nil)
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Access-Control-Request-Method", "DELETE")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("expected 204, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected no allow headers for DELETE preflight, got %q", got)
		}
		if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "" {
			t.Fatalf("expected no allow-methods for DELETE preflight, got %q", got)
		}
	})

	t.Run("preflight echoes request headers for simple methods", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/api/scene/list", nil)
		req.Header.Set("Origin", "https://evil.example")
		req.Header.Set("Access-Control-Request-Method", "GET")
		req.Header.Set("Access-Control-Request-Headers", "Content-Type")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Headers"); got != "Content-Type" {
			t.Fatalf("Access-Control-Allow-Headers = %q, want Content-Type", got)
		}
	})

	t.Run("plain OPTIONS without preflight headers passes through", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/api/scene/list", nil)
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected passthrough 200, got %d", rec.Code)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
		}
	})
}
