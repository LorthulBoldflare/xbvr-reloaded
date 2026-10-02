package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	auth "github.com/abbot/go-http-auth"
	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/xbapps/xbvr/pkg/authlog"
	. "github.com/xbapps/xbvr/pkg/otel"
)

const (
	telemetryPlaybackBodyLimit = 256 << 10
	telemetryFinalizeBodyLimit = 4 << 10
)

// telemetryBodyLimitMiddleware applies the playback-report cap before API
// authentication buffers the request body. It is installed only on the
// telemetry route group so large backup and restore requests are unaffected.
func telemetryBodyLimitMiddleware(c *gin.Context) {
	_, span := XBVRTrace.Start(c.Request.Context(), "server.telemetryBodyLimitMiddleware")
	defer span.End()
	limit := int64(telemetryPlaybackBodyLimit)
	if strings.HasSuffix(strings.TrimSuffix(c.Request.URL.Path, "/"), "/finalize") {
		limit = telemetryFinalizeBodyLimit
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	c.Next()
}

// headerCredentialPreview is how many characters of a credential-bearing
// header value are recorded on the request span before truncation.
const headerCredentialPreview = 12

// truncateCredentialHeader masks a credential-bearing header value for
// tracing: enough prefix to tell schemes apart, never the full credential.
// Short values are masked to half their length.
func truncateCredentialHeader(v string) string {
	if len(v) <= headerCredentialPreview {
		return v[:len(v)/2] + "…"
	}
	return v[:headerCredentialPreview] + "…"
}

// truncateCookieHeader masks cookie VALUES while keeping cookie NAMES visible:
// names aren't credentials, values are.
func truncateCookieHeader(v string) string {
	parts := strings.Split(v, ";")
	for i, p := range parts {
		p = strings.TrimSpace(p)
		name, value, found := strings.Cut(p, "=")
		if !found {
			parts[i] = truncateCredentialHeader(p)
			continue
		}
		parts[i] = name + "=" + truncateCredentialHeader(value)
	}
	return strings.Join(parts, "; ")
}

// requestHeaderAttributesMiddleware records every request header as span
// attributes (http.request.header.<name>, lowercased, hyphens → underscores)
// on the request's root span — the otelgin server span. Authorization and
// Cookie carry live credentials (UI/player Basic, MCP Bearer, the
// xbvr_player_session token), so their values are masked (Cookie values only;
// cookie names stay visible). Runs after otelgin so the server span exists;
// a no-op when the span isn't recording.
func requestHeaderAttributesMiddleware(c *gin.Context) {
	span := trace.SpanFromContext(c.Request.Context())
	if !span.IsRecording() {
		return
	}
	attrs := make([]attribute.KeyValue, 0, len(c.Request.Header))
	for name, values := range c.Request.Header {
		key := "http.request.header." + strings.ToLower(strings.ReplaceAll(name, "-", "_"))
		switch {
		case strings.EqualFold(name, "Authorization"):
			masked := make([]string, len(values))
			for i, v := range values {
				masked[i] = truncateCredentialHeader(v)
			}
			attrs = append(attrs, attribute.StringSlice(key, masked))
		case strings.EqualFold(name, "Cookie"):
			masked := make([]string, len(values))
			for i, v := range values {
				masked[i] = truncateCookieHeader(v)
			}
			attrs = append(attrs, attribute.StringSlice(key, masked))
		default:
			attrs = append(attrs, attribute.StringSlice(key, values))
		}
	}
	span.SetAttributes(attrs...)
}

// detachRequestCancelMiddleware strips client-disconnect cancellation from the
// request context. net/http cancels a request's context when the connection
// dies; with VR players churning connections per range request, that aborts
// in-flight SQL (gorm honours ctx cancellation since GetDB returns WithContext
// clones) and post-serve work like session tracking. With the detach, request
// work always runs to completion; serving still stops on disconnect because
// response writes fail. Context values (including the otelgin span) are
// preserved. Runs before otelgin so the entire chain shares the detached
// context.
func detachRequestCancelMiddleware(c *gin.Context) {
	c.Request = c.Request.WithContext(context.WithoutCancel(c.Request.Context()))
}

// recoveryMiddleware replaces gin's default recovery (which writes to stderr)
// with one that logs through slog and records the panic on the gin error list
// so otelgin marks the request span failed.
func recoveryMiddleware(c *gin.Context) {
	_, span := XBVRTrace.Start(c.Request.Context(), "server.recoveryMiddleware")
	defer span.End()
	defer func() {
		if rec := recover(); rec != nil {
			err, ok := rec.(error)
			if !ok {
				err = fmt.Errorf("%v", rec)
			}
			slog.ErrorContext(c.Request.Context(), "Recovered from HTTP handler panic", "error", err, "path", c.Request.URL.Path)
			c.AbortWithError(http.StatusInternalServerError, err)
		}
	}()
	c.Next()
}

// corsWrapper replicates the exact wire behaviour of the previous
// rs/cors Default() middleware:
//   - requests without an Origin header pass through untouched;
//   - simple Origin-bearing requests get "Access-Control-Allow-Origin: *";
//   - OPTIONS preflights get a bare 204, with allow headers only for the
//     simple methods GET/POST/HEAD (anything else is a 204 without allow
//     headers, which browsers treat as denied).
func corsWrapper(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}
		h := w.Header()
		h.Add("Vary", "Origin")
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			h.Add("Vary", "Access-Control-Request-Method")
			h.Add("Vary", "Access-Control-Request-Headers")
			reqMethod := r.Header.Get("Access-Control-Request-Method")
			switch reqMethod {
			case http.MethodGet, http.MethodPost, http.MethodHead:
				h.Set("Access-Control-Allow-Origin", "*")
				h.Set("Access-Control-Allow-Methods", reqMethod)
				if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
					h.Set("Access-Control-Allow-Headers", reqHeaders)
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
}

// uiAuthMiddleware is the gin form of the previous authHandle helper guarding
// the /ui and /web static surfaces. Auth rules are unchanged: a valid
// player-session cookie or the player credential pair (which mints the
// cookie) are accepted as alternatives to the UI Basic credentials.
func uiAuthMiddleware(ctx context.Context, authEnabled bool, authSecret auth.SecretProvider) gin.HandlerFunc {
	if !authEnabled {
		return func(c *gin.Context) { c.Next() }
	}
	authenticator := auth.NewBasicAuthenticator("default", authSecret)
	return func(c *gin.Context) {
		reqCtx := c.Request.Context()
		_, span := XBVRTrace.Start(reqCtx, "server.uiAuthMiddleware")
		defer span.End()
		e := authlog.Start(reqCtx, "ui", c.Request, nil)
		defer e.Done()
		markPresented(reqCtx, e, c.Request)
		if hasValidPlayerSession(reqCtx, c.Request) {
			e.AuthMethod = "cookie"
			e.AuthResult = "accepted"
			c.Next()
			return
		}
		// The player credential pair (DeoVR/HereSphere) is accepted as an
		// alternative to the UI credentials, and mints the session cookie
		// so the Basic prompt does not reappear for every asset.
		if user, password, ok := c.Request.BasicAuth(); ok && checkPlayerBasicAuth(reqCtx, user, password) {
			e.AuthMethod = "basic-player"
			e.AuthUser = user
			e.AuthResult = "success"
			setPlayerSessionCookie(reqCtx, e, c.Writer)
			c.Next()
			return
		}
		e.Note("delegating to basic auth (UI credentials)")
		authed := false
		authenticator.Wrap(func(res http.ResponseWriter, req *auth.AuthenticatedRequest) {
			authed = true
			c.Request = &req.Request
		})(c.Writer, c.Request)
		if !authed {
			c.Abort()
			return
		}
		c.Next()
	}
}
