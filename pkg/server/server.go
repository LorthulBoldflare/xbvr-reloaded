package server

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
	"github.com/gregjones/httpcache/diskcache"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/peterbourgon/diskv"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"willnorris.com/go/imageproxy"

	"github.com/xbapps/xbvr/pkg/api"
	"github.com/xbapps/xbvr/pkg/authlog"
	"github.com/xbapps/xbvr/pkg/backup"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/migrations"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/session"
	"github.com/xbapps/xbvr/pkg/tasks"
	"github.com/xbapps/xbvr/ui"
	"github.com/xbapps/xbvr/web"
	"go.opentelemetry.io/otel/metric"
)

var (
	httpRequestsCounter, _ = Meter().Int64Counter("xbvr.http.requests", metric.WithDescription("Number of HTTP requests served (UI, API, media)"))
)

func StartServer(ctx context.Context, version, commit, branch, date string) {
	ctx, span := XBVRTrace.Start(ctx, "server.StartServer")
	common.CurrentVersion = version

	config.LoadConfig(ctx)
	api.CleanupPlaybackTelemetry(ctx)

	// Remove old locks
	models.RemoveAllLocks(ctx)

	// Snapshot the database before any migration touches it, so a failing
	// migration can be recovered from. A failed backup is fatal: the migration
	// that follows may be destructive, and without a backup there would be no
	// way to recover the pre-migration state.
	if _, err := backup.Create(ctx); err != nil {
		slog.ErrorContext(ctx, "Could not create pre-migration database backup; refusing to start", "error", err)
		FatalExit(ctx, 1)
	}
	slog.InfoContext(ctx, "Pre-migration database backup created")
	if _, err := backup.Cleanup(ctx, config.Config.Advanced.BackupRetentionDays); err != nil {
		slog.WarnContext(ctx, "Failed to clean up old database backups", "error", err)
	}

	// Apply every migration before serving anything. The API and webserver must
	// never accept traffic until the schema is fully migrated, so this runs
	// synchronously rather than in the background.
	config.UpdateMigrationStatus(ctx, "", 0, 0, "Starting database migrations...")
	migrations.Migrate(ctx, "0024-drop-actions-old")
	migrations.ProcessCustomSceneRemappingFiles(ctx)
	migrations.Migrate(ctx, "")
	config.CompleteMigration(ctx)

	if _, err := config.EnsureTranscoderToken(ctx); err != nil {
		slog.ErrorContext(ctx, "Could not ensure transcoder token; refusing to start", "error", err)
		FatalExit(ctx, 1)
	}

	go func() {
		ctx, span := DetachedSpan(ctx, "server.checkDependencies")
		defer span.End()
		tasks.CheckDependencies(ctx)
	}()
	models.CheckVolumes(ctx)

	models.InitSites(ctx)

	// CORS — hand-rolled wrapper replicating rs/cors Default() wire behaviour.
	handler := corsWrapper(buildRouter(ctx, version))

	slog.InfoContext(ctx, "XBVR starting", "version", version, "build_date", date)

	// DMS
	if config.Config.Interfaces.DLNA.Enabled {
		go func() {
			ctx, span := DetachedSpan(ctx, "server.startDMS")
			defer span.End()
			tasks.StartDMS(ctx)
		}()
	}

	// DeoVR remote
	go session.DeoRemote(ctx)

	// Cron
	SetupCron(ctx)

	// List binding addresses
	addrs, _ := net.InterfaceAddrs()
	ips := []string{}
	for _, addr := range addrs {
		ip, _ := addr.(*net.IPNet)
		if ip.IP.To4() != nil {
			ips = append(ips, fmt.Sprintf("http://%v:%v/", ip.IP, config.Config.Server.Port))
		}
	}

	// Prepare state
	tasks.UpdateState(ctx)
	config.State.Server.BoundIP = ips
	config.SaveState(ctx)

	// Restore the persisted transcode queue before the sweeper or any worker
	// can claim; reloaded in-flight leases get a fresh heartbeat so the
	// original worker can re-adopt on its next progress post.
	tasks.LoadTranscodeQueue(ctx)
	go tasks.RunWorkSweeper(ctx)
	go tasks.EnsureLocalTranscoder(ctx)

	slog.InfoContext(ctx, "Web UI available", "addresses", strings.Join(ips, ", "))
	if common.IsUIAuthEnabled(ctx) {
		slog.InfoContext(ctx, "MCP endpoint available at /mcp (Streamable HTTP)")
	} else {
		slog.InfoContext(ctx, "MCP endpoint disabled (set UI_USERNAME/UI_PASSWORD to enable)")
	}
	slog.InfoContext(ctx, "Web UI Authentication enabled", "enabled", common.IsUIAuthEnabled(ctx))
	slog.InfoContext(ctx, "Using database", "database_url", common.DATABASE_URL)

	// The ListenAndServe calls below block for the lifetime of the process, so
	// the setup span is ended explicitly here — a deferred End() would never
	// fire and the span would never be exported.
	span.End()

	httpAddr := fmt.Sprintf("%v:%v", config.Config.Server.BindAddress, config.Config.Server.Port)
	metricsHandler := metricMiddleware(handler)
	if common.EnvConfig.DebugRequests {
		if err := http.ListenAndServe(httpAddr, requestLogMiddleware(metricsHandler)); err != nil {
			slog.ErrorContext(ctx, "HTTP server failed", "error", err)
			FatalExit(ctx, 1)
		}
	} else {
		if err := http.ListenAndServe(httpAddr, metricsHandler); err != nil {
			slog.ErrorContext(ctx, "HTTP server failed", "error", err)
			FatalExit(ctx, 1)
		}
	}
}

// buildRouter constructs the gin engine that is XBVR's single top-level
// router. Extracted from StartServer so tests can assert the exact
// registered route table (golden route test).
//
// Engine behaviour contract (parity with the previous go-restful/mux stack):
//   - RedirectTrailingSlash=false: resources dual-register both slash forms
//     (see api.RR), so /x and /x/ are served directly with no redirect.
//   - HandleMethodNotAllowed=true: wrong method on an existing path → 405.
//   - RemoveExtraSlash=false: media/proxy handlers read the raw URL path
//     (remote URLs containing "://" must survive routing).
func buildRouter(ctx context.Context, version string) *gin.Engine {
	ctx, span := XBVRTrace.Start(ctx, "server.buildRouter")
	defer span.End()

	// Release mode keeps gin's own stdout chatter off (slog owns all output);
	// detachRequestCancelMiddleware is first so client disconnects never cancel
	// request work; otelgin roots every request's span tree; recovery records
	// panics through slog + the otel span.
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	r.HandleMethodNotAllowed = true
	r.RemoveExtraSlash = false
	r.Use(detachRequestCancelMiddleware)
	r.Use(otelgin.Middleware("xbvr"))
	r.Use(requestHeaderAttributesMiddleware)
	r.Use(recoveryMiddleware)

	gzipMw := gzip.Gzip(gzip.DefaultCompression)

	// API endpoints. apiAuthMiddleware self-exempts /api/dms/; the DMS group
	// is registered separately so streaming responses skip gzip.
	telemetryG := r.Group("/api/telemetry", telemetryBodyLimitMiddleware, apiAuthMiddleware, gzipMw)
	api.TelemetryResource{}.RegisterRoutes(telemetryG)

	// External transcoder pull API. Own bearer token, no gzip (progress posts
	// and preview uploads), not behind apiAuthMiddleware.
	transcoderG := r.Group("/api/transcoder", transcoderAuthMiddleware)
	api.TranscoderResource{}.RegisterRoutes(transcoderG)

	apiG := r.Group("/api", apiAuthMiddleware, gzipMw)
	api.SceneResource{}.RegisterRoutes(apiG.Group("/scene"))
	api.ActorResource{}.RegisterRoutes(apiG.Group("/actor"))
	api.TaskResource{}.RegisterRoutes(apiG.Group("/task"))
	api.ConfigResource{}.RegisterRoutes(apiG.Group("/options"))
	api.FilesResource{}.RegisterRoutes(apiG.Group("/files"))
	api.PlaylistResource{}.RegisterRoutes(apiG.Group("/playlist"))
	api.AkaResource{}.RegisterRoutes(apiG.Group("/aka"))
	api.TagGroupResource{}.RegisterRoutes(apiG.Group("/tag_group"))
	api.ExternalReference{}.RegisterRoutes(apiG.Group("/extref"))
	api.BackupResource{}.RegisterRoutes(apiG.Group("/backup"))
	api.DeoVRDeeplinkResource{}.RegisterRoutes(apiG.Group("/deovr"))

	dmsG := r.Group("/api/dms", apiAuthMiddleware)
	api.DMSResource{}.RegisterRoutes(dmsG)

	// Player endpoints live outside /api and use their own auth middleware.
	api.DeoVRResource{}.RegisterRoutes(r.Group("/deovr", gzipMw))
	api.HeresphereResource{}.RegisterRoutes(r.Group("/heresphere", gzipMw))

	// Root: everyone lands on the login page first; a valid session cookie
	// there forwards straight to the Web UI.
	r.GET("/", func(c *gin.Context) {
		ctx := c.Request.Context()
		_, span := XBVRTrace.Start(ctx, "server.rootRedirect")
		defer span.End()
		e := authlog.Start(ctx, "root", c.Request, nil)
		e.PlayerClient = isPlayerClient(ctx, c.Request)
		e.RedirectTo = "/login"
		e.Done()
		c.Redirect(http.StatusFound, "/login")
	})

	// Static files. /ui and /web (no trailing slash) keep the previous 307
	// redirect to the slash form; the redirect itself is unauthenticated, the
	// target is not.
	uiAuth := uiAuthMiddleware(ctx, common.IsUIAuthEnabled(ctx), common.GetUISecret)
	r.GET("/ui", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/ui/") })
	r.GET("/web", func(c *gin.Context) { c.Redirect(http.StatusTemporaryRedirect, "/web/") })
	uiG := r.Group("/ui", uiAuth)
	uiG.Any("/*filepath", gin.WrapH(http.StripPrefix("/ui/", http.FileServer(ui.GetFileSystem(common.EnvConfig.Debug)))))
	// New SPA (React), same auth semantics as /ui/.
	webG := r.Group("/web", uiAuth)
	webG.Any("/*filepath", gin.WrapH(http.StripPrefix("/web/", web.GetHandler(common.EnvConfig.Debug))))

	// Login page (issues the xbvr_player_session cookie). Standalone
	// handler: reachable without prior auth, open to all clients.
	r.Any("/login", gin.WrapF(loginHandler))

	// Imageproxy. Two backends behind the context handler: a persistent disk
	// cache for attributed requests, and a NopCache for zero-id (unattributed,
	// transient) requests. See ImageProxyContextHandler for the routing rule.
	// These media surfaces intentionally carry no auth (unchanged behaviour).
	cachingProxy, noCacheProxy := newImageProxyBackends(ctx, filepath.Join(common.AppDir, "imageproxy"), false)
	r.Any("/img/*rest", gin.WrapH(newImageProxyHandler(ctx, cachingProxy, noCacheProxy)))
	hmp := NewHeatmapThumbnailProxy(cachingProxy, diskCache(ctx, filepath.Join(common.AppDir, "heatmapthumbnailproxy")))
	r.Any("/imghm/*rest", gin.WrapH(http.StripPrefix("/imghm", hmp)))
	downloadhandler := DownloadHandler{}
	r.Any("/download/*rest", gin.WrapH(http.StripPrefix("/download/", downloadhandler)))
	myfileshandler := MyFilesHandler{}
	r.Any("/myfiles/*rest", gin.WrapH(http.StripPrefix("/myfiles/", myfileshandler)))

	// MCP endpoint (Streamable HTTP). Only served when UI auth is enabled —
	// without UI credentials there would be no bearer token to protect it,
	// so the route is not registered at all (requests fall through to 404).
	// See mcpAuthMiddleware for the token check.
	if common.IsUIAuthEnabled(ctx) {
		mcpServer := newMCPServer(ctx, version)
		r.Any("/mcp", gin.WrapH(mcpAuthMiddleware(ctx, mcp.NewStreamableHTTPHandler(
			func(req *http.Request) *mcp.Server { return mcpServer }, nil))))
	}

	return r
}

// transcoderAuthMiddleware checks the dedicated transcoder bearer token.
// The token is always required (independent of UI auth); an empty expected
// value is treated as a failed check.
func transcoderAuthMiddleware(c *gin.Context) {
	ctx := c.Request.Context()
	_, span := XBVRTrace.Start(ctx, "server.transcoderAuthMiddleware")
	defer span.End()
	token := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	expected := config.TranscoderToken(ctx)
	if expected == "" || token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(expected)) != 1 {
		c.String(http.StatusUnauthorized, "401: Unauthorized")
		c.Abort()
		return
	}
	c.Next()
}

// metricMiddleware counts every HTTP request served by XBVR (UI, API, media),
// so the metric pipeline reflects overall server traffic.
func metricMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpRequestsCounter.Add(r.Context(), 1)
		next.ServeHTTP(w, r)
	})
}

// newImageProxyBackends builds the two imageproxy instances used behind the
// /img context handler: a persistent disk-cache proxy for attributed
// requests (ForceCache, FollowRedirects) and a NopCache proxy for zero-id
// (unattributed, transient) requests. Both share the force-cache transport
// and the same hardening. Tests use this exact constructor so the behaviour
// suite exercises the production wiring.
//
// skipBlocklist must be false in production. Tests with loopback upstreams
// set it true: the DenyHosts list and the SSRF-safe transport wrapper are
// then omitted (both block loopback by design), while the cache-header
// forcing — the part of the transport that is xbvr code — stays in place.
func newImageProxyBackends(ctx context.Context, cachePath string, skipBlocklist bool) (caching, noCache *imageproxy.Proxy) {
	ctx, span := XBVRTrace.Start(ctx, "server.newImageProxyBackends")
	defer span.End()
	transport := NewForceCacheTransport(skipBlocklist)
	caching = imageproxy.NewProxy(transport, diskCache(ctx, cachePath))
	caching.ForceCache = true
	noCache = imageproxy.NewProxy(transport, imageproxy.NopCache)
	for _, p := range []*imageproxy.Proxy{caching, noCache} {
		p.FollowRedirects = true
		p.UserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/108.0.0.0 Safari/537.36"
		if !skipBlocklist {
			// SSRF protection: never fetch loopback, link-local or private-range
			// targets. Relative remote URLs are rejected too (no DefaultBaseURL) —
			// all legitimate uses proxy absolute http(s) image URLs. Non-http(s)
			// schemes fail in the HTTP transport before any fetch happens.
			p.DenyHosts = deniedProxyHosts
		}
		// If the client request has a cache-control header (such as 'no-cache'), pass them
		// onto the imageproxy so that this can be respected.
		p.PassRequestHeaders = append(p.PassRequestHeaders, "Cache-Control")
	}
	return caching, noCache
}

// newImageProxyHandler assembles the full /img handler chain: context
// parsing, recording and cache routing, wrapped in the outgoing short
// client-cache header override.
func newImageProxyHandler(ctx context.Context, caching, noCache http.Handler) http.Handler {
	ctx, span := XBVRTrace.Start(ctx, "server.newImageProxyHandler")
	defer span.End()
	return ForceShortCacheHandler(ctx, NewImageProxyContextHandler(caching, noCache))
}

func diskCache(ctx context.Context, path string) *diskcache.Cache {
	ctx, span := XBVRTrace.Start(ctx, "server.diskCache")
	defer span.End()
	d := diskv.New(diskv.Options{
		BasePath:  path,
		Transform: func(s string) []string { return []string{s[0:2], s[2:4]} },
	})
	return diskcache.NewWithDiskv(d)
}

// requestLogMiddleware logs each request at Info level; it replaces the
// former third-party gowww/log DebugRequests middleware. The middleware is
// only installed when DebugRequests is set, so Info keeps DEBUG_REQUESTS
// working independently of the DEBUG flag (which controls the global level).
func requestLogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		slog.InfoContext(r.Context(), "request", "method", r.Method, "path", r.URL.RequestURI(), "remote", r.RemoteAddr)
		next.ServeHTTP(w, r)
	})
}
