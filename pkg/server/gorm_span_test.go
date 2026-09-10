package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/uptrace/opentelemetry-go-extra/otelgorm"
	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Traditional *gorm.DB chains (db.Where(...).First(&x)) parent their otelgorm
// span on Statement.Context. Because models.GetDB returns a per-call
// WithContext(ctx) clone, that context carries the otelgin server span — so
// the SQL must nest under the request instead of exporting an orphaned root.
// This guards the GetDB contract against regressing to the raw pooled handle.
func TestGormSpanNestsUnderRequest(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	orig := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(orig) })

	raw, err := gorm.Open(sqlite.Open(":memory:"))
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.AutoMigrate(&models.KV{}); err != nil {
		t.Fatal(err)
	}
	// The production handle registers the otelgorm plugin in GetCommonDB; the
	// swapped-in test handle needs it too to produce the gorm.* spans.
	if err := raw.Use(otelgorm.NewPlugin()); err != nil {
		t.Fatal(err)
	}
	restore := models.SetCommonDBForTests(context.Background(), raw)
	defer restore()
	if err := raw.Create(&models.KV{Key: "test", Value: "v"}).Error; err != nil {
		t.Fatal(err)
	}

	// otelgin captures the provider at construction time — build after swap.
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.Use(otelgin.Middleware("xbvr"))
	r.Use(recoveryMiddleware)
	r.GET("/test", func(c *gin.Context) {
		db, _ := models.GetDB(c.Request.Context())
		var kv models.KV
		// Traditional chain: no WithContext at the call site. It must still
		// inherit the request context via the GetDB clone.
		if err := db.Where("`key` = ?", "test").First(&kv).Error; err != nil {
			t.Errorf("query failed: %v", err)
		}
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var serverSpan sdktrace.ReadOnlySpan
	var gormSpan sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		switch s.Name() {
		case "GET /test":
			serverSpan = s
		case "gorm.Query":
			gormSpan = s
		}
	}
	if serverSpan == nil {
		t.Fatalf("otelgin server span not found; ended spans: %v", spanNames(sr))
	}
	if gormSpan == nil {
		t.Fatalf("gorm.Query span not found; ended spans: %v", spanNames(sr))
	}

	// The gorm span must be part of the request trace and parented — not an
	// orphaned root. Its immediate parent is models.GetDB (which enriched the
	// statement context), itself a child of the otelgin server span.
	if gormSpan.SpanContext().TraceID() != serverSpan.SpanContext().TraceID() {
		t.Fatalf("gorm span trace = %v, want request trace %v",
			gormSpan.SpanContext().TraceID(), serverSpan.SpanContext().TraceID())
	}
	if gormSpan.Parent().IsRemote() || !gormSpan.Parent().IsValid() {
		t.Fatalf("gorm span has no local parent (orphaned root): %v", gormSpan.Parent())
	}
}

func spanNames(sr *tracetest.SpanRecorder) []string {
	names := []string{}
	for _, s := range sr.Ended() {
		names = append(names, s.Name())
	}
	return names
}
