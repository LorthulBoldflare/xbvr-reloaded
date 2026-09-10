package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Every request header is recorded as an attribute on the OTELgin server span
// (the root of the request trace), with Authorization and Cookie values masked
// so live credentials never land in the telemetry backend. Uses the global
// provider swap *before* engine construction because otelgin captures the
// provider at that point.
func TestRequestHeaderAttributesOnRootSpan(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	orig := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(orig) })

	r := gin.New()
	r.Use(otelgin.Middleware("xbvr"))
	r.Use(requestHeaderAttributesMiddleware)
	r.GET("/test", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-Custom-Test", "foo")
	req.Header.Set("Authorization", "Bearer abcdef1234567890SECRET")
	req.Header.Set("Cookie", "theme=dark; xbvr_player_session=0123456789abcdefSESSION")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	var serverSpan sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "GET /test" && s.SpanKind() == 2 { // server
			serverSpan = s
		}
	}
	if serverSpan == nil {
		t.Fatal("otelgin server span not found")
	}

	attrs := map[string]string{}
	for _, kv := range serverSpan.Attributes() {
		attrs[string(kv.Key)] = strings.Join(kv.Value.AsStringSlice(), "\n")
	}

	if got := attrs["http.request.header.x_custom_test"]; got != "foo" {
		t.Errorf("x_custom_test = %q, want %q", got, "foo")
	}
	if got := attrs["http.request.header.authorization"]; got != "Bearer abcde…" {
		t.Errorf("authorization = %q, want %q", got, "Bearer abcde…")
	}
	// Cookie: names visible, values masked (every cookie value, since a
	// cookie may be the session credential).
	if got := attrs["http.request.header.cookie"]; got != "theme=da…; xbvr_player_session=0123456789ab…" {
		t.Errorf("cookie = %q, want %q", got, "theme=da…; xbvr_player_session=0123456789ab…")
	}

	// No full credential may appear in any attribute value.
	joined := strings.Join(mapValues(attrs), "\n")
	for _, secret := range []string{"SECRET", "SESSION"} {
		if strings.Contains(joined, secret) {
			t.Errorf("full credential fragment %q leaked into span attributes", secret)
		}
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
