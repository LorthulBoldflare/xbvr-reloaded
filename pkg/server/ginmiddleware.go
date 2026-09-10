package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	auth "github.com/abbot/go-http-auth"
	"github.com/gin-gonic/gin"

	"github.com/xbapps/xbvr/pkg/authlog"
	. "github.com/xbapps/xbvr/pkg/otel"
)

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
