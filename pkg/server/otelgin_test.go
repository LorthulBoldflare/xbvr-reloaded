package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// The otelgin middleware must root every request's span tree: handlers calling
// XBVRTrace.Start(c.Request.Context()) nest under the server span because
// otelgin stores it in the request context (AGENTS.md trace-attribution
// policy). The assertion is provider-agnostic: the handler observes the active
// span in its request context, and it must be the otelgin server span.
func TestOtelginRootsRequestSpanTree(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	orig := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(orig) })

	// otelgin.Middleware captures the global provider at construction time, so
	// build the engine only after swapping in the test provider.
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.Use(otelgin.Middleware("xbvr"))
	r.Use(recoveryMiddleware)

	var handlerSpan trace.SpanContext
	g := r.Group("/api", apiAuthMiddleware)
	g.GET("/ping", func(c *gin.Context) {
		// What every instrumented handler sees as its parent context.
		handlerSpan = trace.SpanFromContext(c.Request.Context()).SpanContext()
		c.Status(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var serverSpan sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "GET /api/ping" {
			serverSpan = s
		}
	}
	if serverSpan == nil {
		names := []string{}
		for _, s := range sr.Ended() {
			names = append(names, s.Name())
		}
		t.Fatalf("otelgin server span not found; ended spans: %v", names)
	}
	if got := serverSpan.SpanKind(); got != trace.SpanKindServer {
		t.Fatalf("server span kind = %v, want Server", got)
	}

	// The handler's request context must carry the otelgin server span as the
	// active span — so spans started from it are children of the request.
	if !handlerSpan.IsValid() {
		t.Fatal("handler request context carries no active span")
	}
	if handlerSpan.TraceID() != serverSpan.SpanContext().TraceID() ||
		handlerSpan.SpanID() != serverSpan.SpanContext().SpanID() {
		t.Fatalf("handler active span = %v, want otelgin server span %v",
			handlerSpan, serverSpan.SpanContext())
	}
}
