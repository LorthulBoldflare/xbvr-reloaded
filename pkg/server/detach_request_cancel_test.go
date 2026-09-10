package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// detachRequestCancelMiddleware must strip cancellation from the request
// context (a client disconnect must not cancel handler work — in-flight SQL,
// session tracking, post-serve flushing) while preserving context values
// (the otelgin span, auth markers, ...).
func TestDetachRequestCancelMiddleware(t *testing.T) {
	r := gin.New()
	r.Use(detachRequestCancelMiddleware)

	type ctxKey struct{}
	var doneCh <-chan struct{}
	valuePreserved := false
	r.GET("/test", func(c *gin.Context) {
		doneCh = c.Request.Context().Done()
		valuePreserved = c.Request.Context().Value(ctxKey{}) == "yes"
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	reqCtx, cancel := context.WithCancel(context.WithValue(req.Context(), ctxKey{}, "yes"))
	defer cancel()
	if reqCtx.Done() == nil {
		t.Fatal("incoming request ctx must be cancellable for this test to mean anything")
	}
	req = req.WithContext(reqCtx)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if doneCh != nil {
		t.Fatal("request context must not be cancellable after the detach middleware")
	}
	if !valuePreserved {
		t.Fatal("context values must survive the detach middleware")
	}
}
