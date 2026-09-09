package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	auth "github.com/abbot/go-http-auth"
	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"
	restfullog "github.com/emicklei/go-restful/v3/log"
	"github.com/gammazero/nexus/v3/router"
	"github.com/gammazero/nexus/v3/wamp"
	"github.com/go-openapi/spec"
	"github.com/gorilla/mux"
	"github.com/gregjones/httpcache/diskcache"
	"github.com/koding/websocketproxy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/peterbourgon/diskv"
	"github.com/rs/cors"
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
	wsAddr = common.WsAddr
)

var (
	httpRequestsCounter, _ = Meter().Int64Counter("xbvr.http.requests", metric.WithDescription("Number of HTTP requests served (UI, API, media)"))
)

func authHandle(ctx context.Context, pattern string, authEnabled bool, authSecret auth.SecretProvider, handler http.Handler) {
	ctx, span := XBVRTrace.Start(ctx, "server.authHandle")
	defer span.End()
	if authEnabled {
		authenticator := auth.NewBasicAuthenticator("default", authSecret)
		basicWrapped := authenticator.Wrap(func(res http.ResponseWriter, req *auth.AuthenticatedRequest) {
			http.StripPrefix(pattern, handler).ServeHTTP(res, &req.Request)
		})
		// A valid player-session cookie (minted by a native DeoVR/HereSphere
		// login) is accepted as an alternative to Basic Auth, so the headset
		// browser reaches the Web UI without a second login.
		http.HandleFunc(pattern, func(res http.ResponseWriter, req *http.Request) {
			reqCtx := req.Context()
			e := authlog.Start(reqCtx, "ui", req, nil)
			defer e.Done()
			markPresented(reqCtx, e, req)
			if hasValidPlayerSession(reqCtx, req) {
				e.AuthMethod = "cookie"
				e.AuthResult = "accepted"
				http.StripPrefix(pattern, handler).ServeHTTP(res, req)
				return
			}
			// The player credential pair (DeoVR/HereSphere) is accepted as an
			// alternative to the UI credentials, and mints the session cookie
			// so the Basic prompt does not reappear for every asset.
			if user, password, ok := req.BasicAuth(); ok && checkPlayerBasicAuth(reqCtx, user, password) {
				e.AuthMethod = "basic-player"
				e.AuthUser = user
				e.AuthResult = "success"
				setPlayerSessionCookie(reqCtx, e, res)
				http.StripPrefix(pattern, handler).ServeHTTP(res, req)
				return
			}
			e.Note("delegating to basic auth (UI credentials)")
			basicWrapped(res, req)
		})
	} else {
		http.Handle(pattern, http.StripPrefix(pattern, handler))
	}
}

func StartServer(ctx context.Context, version, commit, branch, date string) {
	ctx, span := XBVRTrace.Start(ctx, "server.StartServer")
	defer span.End()
	common.CurrentVersion = version

	config.LoadConfig(ctx)
	common.CopyXbvrData(ctx)

	// Remove old locks
	models.RemoveAllLocks(ctx)

	// Snapshot the database before any migration touches it, so a failing
	// migration can be recovered from. A failed backup is fatal: the migration
	// that follows may be destructive, and without a backup there would be no
	// way to recover the pre-migration state.
	if _, err := backup.Create(ctx); err != nil {
		slog.ErrorContext(ctx, "Could not create pre-migration database backup; refusing to start", "error", err)
		os.Exit(1)
	}
	slog.InfoContext(ctx, "Pre-migration database backup created")

	// Apply every migration before serving anything. The API and webserver must
	// never accept traffic until the schema is fully migrated, so this runs
	// synchronously rather than in the background.
	config.UpdateMigrationStatus(ctx, "", 0, 0, "Starting database migrations...")
	migrations.Migrate(ctx, "0024-drop-actions-old")
	migrations.ProcessCustomSceneRemappingFiles(ctx)
	migrations.Migrate(ctx, "")
	config.CompleteMigration(ctx)

	go tasks.CheckDependencies(ctx)
	models.CheckVolumes(ctx)

	models.InitSites(ctx)

	restful.DefaultContainer.EnableContentEncoding(true)
	restful.DefaultContainer.Filter(apiAuthFilter)
	// go-restful logs package-internally (duplicate routes, compressor
	// failures, invalid paths); bridge it into slog instead of its default
	// stderr logger.
	restfullog.SetLogger(common.StdLogBridge{Source: "restful", Level: slog.LevelWarn})

	// API endpoints
	ws := new(restful.WebService)
	ws.Route(ws.GET("/").To(func(req *restful.Request, resp *restful.Response) {
		// Everyone lands on the login page first; a valid session cookie
		// there forwards straight to the Web UI.
		e := authlog.Start(req.Request.Context(), "root", req.Request, nil)
		e.PlayerClient = isPlayerClient(req.Request.Context(), req.Request)
		e.RedirectTo = "/login"
		e.Done()
		resp.AddHeader("Location", "/login")
		resp.WriteHeader(http.StatusFound)
	}))

	restful.Add(ws)
	restful.Add(api.SceneResource{}.WebService())
	restful.Add(api.ActorResource{}.WebService())
	restful.Add(api.TaskResource{}.WebService())
	restful.Add(api.DMSResource{}.WebService())
	restful.Add(api.ConfigResource{}.WebService())
	restful.Add(api.FilesResource{}.WebService())
	restful.Add(api.DeoVRResource{}.WebService())
	restful.Add(api.DeoVRDeeplinkResource{}.WebService())
	restful.Add(api.HeresphereResource{}.WebService())
	restful.Add(api.PlaylistResource{}.WebService())
	restful.Add(api.AkaResource{}.WebService())
	restful.Add(api.TagGroupResource{}.WebService())
	restful.Add(api.ExternalReference{}.WebService())
	restful.Add(api.BackupResource{}.WebService())

	restConfig := restfulspec.Config{
		WebServices: restful.RegisteredWebServices(),
		APIPath:     "/api.json",
		PostBuildSwaggerObjectHandler: func(swo *spec.Swagger) {
			e := spec.VendorExtensible{}
			e.AddExtension("x-logo", map[string]interface{}{
				"url": "/ui/icons/xbvr-512.png",
			})

			swo.Info = &spec.Info{
				InfoProps: spec.InfoProps{
					Title:   "XBVR API",
					Version: common.CurrentVersion,
				},
				VendorExtensible: e,
			}
			swo.Tags = []spec.Tag{
				{
					TagProps: spec.TagProps{
						Name:        "Config",
						Description: "Endpoints used by options screen",
					},
				},
				{
					TagProps: spec.TagProps{
						Name:        "DeoVR",
						Description: "Endpoints for interfacing with DeoVR player",
					},
				},
				{
					TagProps: spec.TagProps{
						Name:        "HereSphere",
						Description: "Endpoints for interfacing with HereSphere player",
					},
				},
			}
		},
	}
	restful.Add(restfulspec.NewOpenAPIService(restConfig))

	// Static files
	authHandle(ctx, "/ui/", common.IsUIAuthEnabled(ctx), common.GetUISecret, http.FileServer(ui.GetFileSystem(common.EnvConfig.Debug)))
	// New SPA (React), same auth semantics as /ui/.
	authHandle(ctx, "/web/", common.IsUIAuthEnabled(ctx), common.GetUISecret, web.GetHandler(common.EnvConfig.Debug))

	// Login page (issues the xbvr_player_session cookie). Standalone
	// handler: reachable without prior auth, open to all clients.
	http.HandleFunc("/login", loginHandler)

	// Imageproxy. Two backends behind the context handler: a persistent disk
	// cache for attributed requests, and a NopCache for zero-id (unattributed,
	// transient) requests. See ImageProxyContextHandler for the routing rule.
	r := mux.NewRouter()
	cachingProxy, noCacheProxy := newImageProxyBackends(ctx, filepath.Join(common.AppDir, "imageproxy"), false)
	r.PathPrefix("/img/").Handler(newImageProxyHandler(ctx, cachingProxy, noCacheProxy))
	hmp := NewHeatmapThumbnailProxy(cachingProxy, diskCache(ctx, filepath.Join(common.AppDir, "heatmapthumbnailproxy")))
	r.PathPrefix("/imghm/").Handler(http.StripPrefix("/imghm", hmp))
	downloadhandler := DownloadHandler{}
	r.PathPrefix("/download/").Handler(http.StripPrefix("/download/", downloadhandler))
	myfileshandler := MyFilesHandler{}
	r.PathPrefix("/myfiles/").Handler(http.StripPrefix("/myfiles/", myfileshandler))
	r.SkipClean(true)

	r.PathPrefix("/").Handler(http.DefaultServeMux)

	// CORS
	handler := cors.Default().Handler(r)

	// WAMP router
	routerConfig := &router.Config{
		Debug: false,
		RealmConfigs: []*router.RealmConfig{
			{
				URI:           wamp.URI("default"),
				AnonymousAuth: true,
				AllowDisclose: false,
			},
		},
	}

	// The nexus WAMP router logs through any stdlib-shaped logger; bridge it
	// into slog instead of the stdlib default (stderr).
	wampRouter, err := router.NewRouter(routerConfig, common.StdLogBridge{Source: "wamp-router", Level: slog.LevelInfo})
	if err != nil {
		slog.ErrorContext(ctx, "Failed to create WAMP router", "error", err)
		os.Exit(1)
	}
	defer wampRouter.Close()

	// Run websocket server. Bound to loopback (see common.WsAddr); the
	// default origin check applies (Origin host must match the Host header).
	wss := router.NewWebsocketServer(wampRouter)
	wsCloser, err := wss.ListenAndServe(wsAddr)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to start websocket server", "error", err)
		os.Exit(1)
	}
	defer wsCloser.Close()

	// Proxy websocket
	wsURL, err := url.Parse("ws://" + wsAddr)
	if err != nil {
		slog.ErrorContext(ctx, "Failed to parse websocket URL", "error", err)
		os.Exit(1)
	}

	http.HandleFunc("/ws/", func(w http.ResponseWriter, req *http.Request) {
		// When UI auth is enabled, require the same credentials on the
		// websocket proxy. Browsers send cached basic-auth credentials on the
		// same-origin WS handshake, so the UI works unchanged, while a
		// cross-origin (e.g. DNS-rebinding) page cannot authenticate. A valid
		// player-session cookie (attached by the browser to the same-origin
		// handshake) is accepted as an alternative credential.
		e := authlog.Start(req.Context(), "ws", req, nil)
		reqCtx := req.Context()
		markPresented(reqCtx, e, req)
		if common.IsUIAuthEnabled(reqCtx) {
			if hasValidPlayerSession(reqCtx, req) {
				e.AuthMethod = "cookie"
				e.AuthResult = "accepted"
			} else {
				user, password, ok := req.BasicAuth()
				uiOK := ok && user == common.EnvConfig.UIUsername && checkUIPassword(reqCtx, password)
				playerOK := !uiOK && checkPlayerBasicAuth(reqCtx, user, password)
				if !uiOK && !playerOK {
					if ok {
						e.AuthMethod = "basic"
						e.AuthUser = user
						e.AuthResult = "failed"
					} else {
						e.AuthMethod = "none"
						e.AuthResult = "denied"
					}
					e.Done()
					w.Header().Set("WWW-Authenticate", `Basic realm="default"`)
					http.Error(w, "401: Unauthorized", http.StatusUnauthorized)
					return
				}
				if playerOK {
					e.AuthMethod = "basic-player"
				} else {
					e.AuthMethod = "basic-ui"
				}
				e.AuthUser = user
				e.AuthResult = "success"
			}
		} else {
			e.Note("auth disabled, allowing handshake")
		}
		// CSWSH note: a websocket initiated by a standard web page (Origin
		// header present) should originate from the XBVR UI itself, i.e. the
		// Origin host equals the request Host. Players are non-standard
		// browsers whose Origin headers cannot be relied upon, so a mismatch
		// is logged but the request is allowed. Non-browser clients without
		// an Origin header are unaffected.
		if !wsOriginAllowed(reqCtx, req) {
			slog.WarnContext(req.Context(), "websocket request with non-matching Origin — allowing (non-standard browser)",
				"origin", req.Header.Get("Origin"), "host", req.Host)
			e.Note("origin mismatch on handshake (allowed): Origin %q vs Host %q",
				req.Header.Get("Origin"), req.Host)
		}
		e.Note("handshake accepted, proxying (stream payload not captured)")
		e.Done()
		// The origin has been validated above; remove it so the WAMP server's
		// own same-host check (which sees the loopback backend address, not
		// the UI host) does not reject the forwarded request.
		req.Header.Del("Origin")
		handler := websocketproxy.ProxyHandler(wsURL)
		handler.ServeHTTP(w, req)
	})

	// MCP endpoint (Streamable HTTP). Only served when UI auth is enabled —
	// without UI credentials there would be no bearer token to protect it,
	// so the route is not registered at all (requests fall through to 404).
	// See mcpAuthMiddleware for the token check.
	if common.IsUIAuthEnabled(ctx) {
		mcpServer := newMCPServer(ctx, version)
		http.Handle("/mcp", mcpAuthMiddleware(ctx, mcp.NewStreamableHTTPHandler(
			func(r *http.Request) *mcp.Server { return mcpServer }, nil)))
	}

	// WAMP publishing of log lines is handled by the slog fanout handler
	// installed in common.InitLogging (replaces the former logrus WampHook).

	slog.InfoContext(ctx, "XBVR starting", "version", version, "build_date", date)

	// DMS
	if config.Config.Interfaces.DLNA.Enabled {
		go tasks.StartDMS(ctx)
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

	slog.InfoContext(ctx, "Web UI available", "addresses", strings.Join(ips, ", "))
	if common.IsUIAuthEnabled(ctx) {
		slog.InfoContext(ctx, "MCP endpoint available at /mcp (Streamable HTTP)")
	} else {
		slog.InfoContext(ctx, "MCP endpoint disabled (set UI_USERNAME/UI_PASSWORD to enable)")
	}
	slog.InfoContext(ctx, "Web UI Authentication enabled", "enabled", common.IsUIAuthEnabled(ctx))
	slog.InfoContext(ctx, "Using database", "database_url", common.DATABASE_URL)

	httpAddr := fmt.Sprintf("%v:%v", config.Config.Server.BindAddress, config.Config.Server.Port)
	metricsHandler := metricMiddleware(handler)
	if common.EnvConfig.DebugRequests {
		if err := http.ListenAndServe(httpAddr, requestLogMiddleware(metricsHandler)); err != nil {
			slog.ErrorContext(ctx, "HTTP server failed", "error", err)
			os.Exit(1)
		}
	} else {
		if err := http.ListenAndServe(httpAddr, metricsHandler); err != nil {
			slog.ErrorContext(ctx, "HTTP server failed", "error", err)
			os.Exit(1)
		}
	}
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
