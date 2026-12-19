# XBVR — Agent Guide

XBVR is a VR video library manager: Go backend (`main.go` → `pkg/`) serving the embedded React UI, an optional legacy Vue UI, and player/media APIs.

## External File Loading

CRITICAL: When you encounter a file reference (e.g., `web/src/components/vr/README.md` for details on VR rendering), use your Read tool to load it on a need-to-know basis. They're relevant to the SPECIFIC task at hand.

Instructions:

- Do NOT preemptively load all references - use lazy loading based on actual need
- When loaded, treat content as mandatory instructions that override defaults
- Follow references recursively when needed

## Repository layout

- `pkg/` — Go backend. `pkg/api` REST resources (gin), `pkg/server` static/media serving + auth, `pkg/models` GORM models + query builders, `pkg/config` config/state (envconfig defaults, KV store), `pkg/tasks` background jobs/cron, `pkg/scrape` scrapers.
- `ui/` — **old UI** (Vue 2 + Buefy + vue-cli). Feature-complete; kept for reference/back-compat. Do not extend unless asked; do not break it. Fully self-contained: `ui/package.json` + `ui/yarn.lock` + `ui/eslint.config.js` live inside `ui/` (install with `cd ui && yarn install --ignore-engines`). The project root holds no npm/yarn files; all installs use yarn.
- `web/` — **new UI** (React 18 + TypeScript strict + Vite + Tailwind v4, `@tanstack/react-query`, `zustand`), served at `/web/` via `web/fs.go` (embeds `web/dist`, SPA history-mode fallback). This is where new UI work happens.

## Build & test

- Tasks live as file tasks in `.mise-tasks/`. `mise run web` — install + build the new UI (`cd web && yarn install && yarn build`); `mise run dev` — dev watchers (air + both UIs).
- `mise run ui` builds the optional classic Vue UI. `mise run build` depends on the React `web` task, embeds `web/dist`, injects `pkg/version.Version/Commit/Branch/Date` from git via one shared ldflags string (version = current short commit, not the `CURRENT` default) into both `bin/xbvr` and `bin/xbvr-transcoder`. Classic assets are included only when `ui/dist` exists and Go is compiled with `-tags=legacy_ui`. Tasks `cd` to the invocation directory (`MISE_ORIGINAL_CWD`), so running from a worktree builds that worktree.
- `cd web && yarn build` runs `tsc --noEmit` + `vite build` — must stay clean.
- `go build ./...`, `go vet ./...`, `go test ./pkg/...` — must stay clean (no `json1` tag needed; the bundled sqlite ≥3.38 has JSON built into core). Add Go tests for new server behavior (see `pkg/models/model_scene_filesort_test.go` for the in-memory sqlite pattern).

## New UI (`web/`) styleguide

### Design language

Cinematic, dark-first, art-first. Purple accent, green = ok/positive, red = danger/favourite-heart. Never reintroduce the old Bulma look.

- **Tokens**: semantic CSS custom properties in `web/src/index.css`, switched via `[data-theme]` on `<html>`; exposed to Tailwind through `@theme inline` as `bg-page/surface/surface-2/surface-3`, `border-line/line-strong`, `text-fg/muted`, `*-accent/accent-strong/accent-soft/accent-fg`, `*-ok/warn/danger`. **Always use these semantic utilities — never raw color classes** (`bg-white`, `text-gray-500`, …), so light/dark both work.
- **Theme**: persisted in `localStorage` key `xbvr-theme`, applied pre-paint by the inline script in `web/index.html` (`web/src/theme.ts`).
- **Gradients**: `.brand-gradient` (purple→green) for the brand mark; `.btn-gradient` (purple) for primary buttons; subtle fixed radial purple/green tints on the page background; `.scrim` (black gradient) for text-over-artwork.
- **Shape**: tiles/cards `rounded-xl`, cards/sections `rounded-2xl`, buttons/chips `rounded-full` (pill), inputs `rounded-lg`. Hover on media tiles: `ring-2 ring-accent` + lift + deep shadow.
- **Icons**: hand-rolled inline SVGs in `web/src/components/icons.tsx` (Feather-style, 24×24, `stroke="currentColor"`). No emoji as icons — extend `icons.tsx`.

### Layout & structure

- Global chrome is a **collapsible left sidebar** (`web/src/components/Sidebar.tsx`; state persisted in `localStorage` `xbvr-sidebar`, labels hidden when collapsed). No top navbar.
- Routes (`web/src/router.tsx`, history mode under `basename="/web/"`): `/` scene grid, `/scenes/:id` scene page (string `scene_id` in URLs), `/files/:id` file page, `/actors`, `/options/:section`.
- Scene details are a **page, not a modal**: read-only first, `Edit` button toggles edit mode with management controls. Actor details stay a modal.
- The scene grid is a single card grid (`repeat(auto-fill,minmax(230px,1fr))`) — **no card-size controls, no list view**. Availability is a filter (default `available` = "Available right now"), ported exactly as `applyDlState` in `web/src/store/sceneFilters.ts`.
- Scene tiles are 16:9: media fills width, keeps natural proportions, vertically centered (overflow cropped). Tiles overlay: duration + cuepoint count top-left; top-right cluster (left→right) info badges → watched eye → rating digit → watchlist bookmark toggle (green, filled/outline) → favourite heart toggle (red, filled/outline). Unavailable scenes get a centered "Not downloaded" pill; offline-volume scenes "Storage offline".
- Unmatched files can mix into the grid as `FileCard`s behind the "Show unmatched files" filter switch; `/files/:id` shows player + metadata + "Match to scene" (no scene info, no Edit).
- Options is grouped sections (Files, Storage, …); shared chrome in `web/src/routes/options/common.tsx` (`SectionCard`, `Field`, `btnCls`, `btnPrimaryCls` (gradient), `inputCls`). Credentials (player auth + MCP token) live in **Authentication**; webhook triggers live in the sidebar **Actions** menu.

### Coding conventions

- **Server state → TanStack Query** (`api/hooks.ts`, `web/src/queryClient.ts`); **UI/overlay state → zustand** (`web/src/store/`). No prop-drilling for toasts/confirms/modals: `useToastStore`, `useUIStore` (`askConfirm`, `showActorDetails`, …).
- API calls go through `web/src/api/client.ts` (`api.get/post/put/delete`); it prefixes `/api`, JSON-encodes, toasts on error, throws `ApiError`. Use `{ toastOnError: false }` for expected-404/auxiliary calls. DELETE supports a JSON body (the Go API relies on it).
- Types mirror server JSON tags exactly (`web/src/api/types.ts`).
- Images always through `getImageURL(url, size)` (`web/src/lib/image.ts`) — it must stay byte-compatible with the old `ui/src/util/image.js` (decode-before-re-encode for pre-encoded URLs) or proxied thumbnails 404. Every `<img>` needs an `onError` fallback to the bundled placeholder.
- Filter state ↔ URL `?q=` uses the base64 codec in `web/src/lib/base64.ts` — **byte-compatible with the old UI** (`btoa(unescape(encodeURIComponent(JSON.stringify()))`), standard base64, not base64url). Saved searches (`/api/playlist`) share this payload shape across both UIs.
- Keyboard shortcuts exist on the scene grid/page and actor list — always suppress them while focus is in `input/textarea/select` or a modal/popover is open.

### Hard-won pitfalls (do not regress)

1. **`config.web` vs `currentState.web`**: read web UI options from `config.web` (envconfig defaults applied). `currentState.web` can be zero-valued → e.g. `isAvailOpacity: 0` makes covers invisible.
2. **"null" JSON strings**: the server stores some array columns as the literal string `"null"`. `JSON.parse("null")` succeeds → `null`. Every parse of a server JSON-string column must pass through an `Array.isArray` check (see `parseSceneImages`, `draftFromScene`, `EditActor`'s parse).
3. **Legacy payloads**: saved searches / shared links from the old UI may contain `null` arrays and unknown keys — always sanitize via `normalizeSceneFilters` / `normalizeActorFilters` before they enter a store.
4. **ID forms**: page URLs use the string `scene_id`; only `GET /api/scene/{id}` and `alternate_source` accept strings — path mutations (`rate`, `cuepoint`, `selectscript`, `edit`, `preview`) take the **numeric PK** (`scene.id`); `toggle` takes the string in its body. Same for actors (PK-based mutations).
5. **Long-running endpoints**: no client timeout for `POST /api/task/singlescrape`, bundle backup/restore, `GET /api/playlist`, `GET /api/scene/filters`; effectively none for `POST /api/scene/list`.
6. **Server quirks to call verbatim**: `GET /api/task/relink_alt_aource_scenes` (sic, misspelled), redacted secrets round-trip (`"***"` sentinel — the server keeps the stored value when it receives the sentinel; a missing/empty value clears it).
7. **New sort values**: `file_added_desc/asc` (default sort) are server-side additions in `pkg/models/model_scene.go` — keep them working through saved-search round-trips.
8. **Activity state (no websocket)**: there is no websocket/WAMP anymore. Live scrape/rescan status is polled via `GET /api/options/state/activity` (`useActivity` in `web/src/api/hooks.ts`), backed by the in-memory tracker in `pkg/common/activity.go`. Previews: queue via `GET /api/task/preview/status`; the test-preview POST returns `previewFn` in its body and the UI polls the preview file with HEAD before showing it.
9. **Actor availability filter**: `POST /api/actor/list` filters availability only via the `isAvailable`/`isAccessible` flag pair (`applyActorDlState` in `web/src/store/actorFilters.ts`, default `available`). `dlState` is deliberately ignored server-side for actors — the old UI always sends `dlState:"available"` with no control for it. "Available right now" is a live `scene_cast`+`scenes` subquery (`actorAccessibleSceneExists`), NOT `actors.avail_count`: that column excludes hidden scenes but is only refreshed on scrape/import/clean-tags (`CountActorTags`), so it backs only "Downloaded"/"Not downloaded" and the card badge.

## Server conventions (for changes touching Go)

### Context & logging convention

- **Context**: all new functions must take `ctx context.Context` as their first parameter (immediately after the receiver for methods) and pass it through at every call site. Functions whose signature is fixed by an incoming request (net/http, gin, MCP, colly callbacks) keep that signature and extract the context as the first thing they do (`c.Request.Context()` / `r.Context()`). Cron jobs and goroutine bodies take ctx as their first parameter, supplied by the caller's closure or `go` statement. Do not store contexts in structs. Gin request contexts carry no client-disconnect cancellation (`detachRequestCancelMiddleware` strips it at the router boundary) — handlers must not use `ctx.Done()` for disconnect detection; streaming terminates via response write errors.
- **Logging**: all logging uses `log/slog` and the context-aware variants (`slog.InfoContext`, `slog.WarnContext`, `slog.ErrorContext`, `slog.DebugContext`) with the actual operation context — never `context.Background()`/`context.TODO()` at a call site that could receive a real ctx. Use the global default logger; do not create or pass logger instances through functions. Pass structured key-value attributes instead of formatting values into the message string (e.g. `slog.InfoContext(ctx, "Scanning volume", "path", p)`).
  - **Nothing logs by itself — everything goes through slog.** `pkg/otel/setup.go` (`setupOTelSDK`) sets up the OTel pipeline and owns the slog default: `slog.SetDefault(otelslog.NewLogger("XBVR"))` routes every record through the OTel log pipeline. Exporter legs per signal (traces/metrics/logs) are resolved at startup from the environment + a localhost probe (`pkg/otel/exporters.go`, values read with `os.Getenv`): `OTEL_{TRACES,METRICS,LOGS}_EXPORTER` = `console` (stdout, via the `stdout*` exporters) | `file` (the `/tmp/xbvr-{traces,metrics,log}.ndjson` sinks) | `otlp` (OTLP/HTTP — SDK reads `OTEL_EXPORTER_OTLP_*` endpoint/headers itself) | `none`. An explicit endpoint (`OTEL_EXPORTER_OTLP_<SIG>_ENDPOINT` or generic `OTEL_EXPORTER_OTLP_ENDPOINT`) is ALWAYS used (never probed, no fallback). Nothing configured → each signal probes `http://localhost:4318/v1/<sig>` once at startup (empty OTLP export: protobuf first — JSON retried once on 400/415 — 2xx = alive); traces/metrics use it or fall back to noop, logs go to **stdout** and additionally to a live/configured receiver (stdout is never dropped for logs except via an explicit `file`/`none` selection). `OTEL_EXPORTER_OTLP_*` env is stdlib-`os.Getenv`, so `.env` values work too (via `pkg/common`'s `godotenv.Load`, which runs first through the import chain). The stdout exporters under `go.opentelemetry.io/otel/exporters/stdout` are the only code that writes stdout directly; unconfigured signals use the `noop` providers. `setupOTelSDK` also installs the stdlib-`log` bridge and a direct-to-stderr OTel SDK error handler.
  - Third-party loggers are bridged, never left on their own output: `common.StdLogBridge` for Print/Printf/Println-style interfaces (stdlib `log` via `setupOTelSDK`), `common.CronLogBridge` for robfig/cron, and `gormSlogLogger` for gorm (`conn.SetLogger`). These classic interfaces carry no context, so bridged records are emitted with `context.Background()`. OTel SDK self-diagnostics are routed via `otel.SetErrorHandler` straight to stderr (never back into the OTel leg, to avoid recursion). gin runs in `ReleaseMode` so it never writes its own stdout chatter; handler panics go through `recoveryMiddleware` (slog + `c.AbortWithError`, which also marks the otelgin span failed via `c.Errors`).
  - The single deliberate non-slog sink (not diagnostic logging): `pkg/authlog` (opt-in credential-capture audit JSONL — must never flow into slog).
  - **Fatal exits ALWAYS go through `FatalExit(ctx, code)`** (pkg/otel, dot-imported as bare `FatalExit`). Never write `os.Exit` — not in new code, not when touching existing code, no exceptions beyond the two physically unable ones listed below. The OTel SDK batch processors buffer records, and `os.Exit` skips their flush, so the log line explaining a fatal error would be silently dropped. `FatalExit` flushes with a 2s bound, then exits. If you add a new fatal path, use `FatalExit`; if you touch code containing `os.Exit`, convert it. The only two places that keep `os.Exit` (physically unable, do not replicate): `pkg/common/common.go` (init before the pipeline exists; also can't import pkg/otel — cycle) and `pkg/otel/trace.go` (setup itself failed, nothing buffered).

### Distributed tracing / span instrumentation

- **Trace attribution policy.** One trace per unit of work, attached to its origin. Work a user initiates stays in the request's trace: from the handler through every callee — **including detached goroutines it spawns** — it is a single span tree rooted at the otelgin request span. Detached goroutines use `otel.DetachedSpan` (below), which parents to the active span but strips cancellation via `context.WithoutCancel`, so the work survives the response. `trace.WithLinks()` is never used; `trace.WithNewRoot()` appears exactly once, at the cron boundary.
- **Every context-taking function emits a span.** The tracer is the package-level `XBVRTrace` (`pkg/otel/trace.go`, `otel.Tracer("xbvr-reloaded")`). Instrument any function whose signature carries `ctx context.Context` (or a method whose receiver does) by starting a span as the first statement and deferring its end immediately after, so the returned `ctx` carries the new span into callees:
  ```go
  ctx, span := XBVRTrace.Start(ctx, "pkg.FunctionName")
  defer span.End()
  ```
  The span name follows the `package.ExportedOrUnexportedFunction` form (e.g. `models.Scene.Save`, `tasks.RescanVolumes`, `ffprobe.GetProbeDataContext`). Use `. "github.com/xbapps/xbvr/pkg/otel"` as a dot-import so `XBVRTrace` is referenced bare.
- **Per-iteration loop spans use `defer span.End()` inside an anonymous function.** When a loop body warrants its own span per iteration and has any early-exit path (`continue`/`break`/`return`), do **not** hand-place `span.End()` before each exit — that is drift-prone (a future branch without its `End()` leaks an open span). Instead wrap the iteration body in an immediately-invoked closure and use `defer`:
  ```go
  for _, item := range items {
      func() {
          ctx, span := XBVRTrace.Start(ctx, "tasks.processItem")
          defer span.End()
          // body; early exits are plain `return`
      }()
  }
  ```
  This also naturally re-binds `ctx` per iteration. For goroutine fan-out loops, apply the same `defer` inside the goroutine body (see `runScrapers` in `pkg/tasks/content.go`).
- **Packages that must stay fully instrumented** (every context-taking function gets a span): `pkg/api`, `pkg/externalreference`, `pkg/ffprobe`, `pkg/migrations`, `pkg/models`, `pkg/scrape`, `pkg/server`, `pkg/session`, `pkg/tasks`. Exception: `session.deoLoop` is deliberately untraced — see the infinite-loop bullet below. **`pkg/ffprobe` is part of this contract** — `GetProbeData`, `GetProbeDataContext` (all platform variants in `exec_others.go`/`exec_windows.go`), and `SetFFProbeBinPath` are instrumented and must stay that way. Never regress these to untraced state.
- **Cron jobs are their own trace per execution, rooted at the cron job span.** The cron schedule is the trace boundary: each execution starts a fresh root via `newCronSpan(ctx, name)` (`trace.WithNewRoot()`, no links), and everything the execution does — loops and goroutine fan-out included — nests under that root via the returned ctx (plain `XBVRTrace.Start`, e.g. `tasks.runScraper`). Every cron entry point in `pkg/server/cron.go` (`scrapeCron`, `rescanCron`, `actorRescrapeCron`, `stashdbRescrapeCron`, `linkScenesCron`, `generatePreviewCron`, and the inline `@every` jobs `deadSessionCheckCron`/`calculateCacheSizesCron`) uses the `newCronSpan(ctx, name)` helper:
  ```go
  func newCronSpan(ctx context.Context, name string) (context.Context, trace.Span) {
  	return XBVRTrace.Start(ctx, name, trace.WithNewRoot())
  }
  ```
  Any new cron-scheduled job you add in `pkg/server/cron.go` must go through `newCronSpan`. **Exception — idle-guard for heartbeat jobs:** a fixed-cadence job whose body is a guaranteed no-op when the system is idle may check cheap in-memory state *before* calling `newCronSpan` and return without a span when there is nothing to do. The guard itself must be span-free (a ctx-less state read like `session.HasActiveSessionState()`); whenever the body actually runs, `newCronSpan` is still mandatory. This exists so high-frequency jobs don't export an empty trace per tick: `deadSessionCheckCron` (`@every 2s`) guards on an open watch session — no open session → no span, no call. Do not blanket-add `WithNewRoot()` inside shared `pkg/tasks` helpers — those are invoked from request handlers too; keep the new-root decision at the cron boundary. Do not add new roots to request-scoped functions: user-initiated work must remain a **single span attributable to the originating HTTP request**.
  Detached goroutines spawned outside `pkg/server` (API handlers, MCP tools, migration bodies) use `otel.DetachedSpan(ctx, name)` (`pkg/otel/trace.go`): the span parents to the trigger's active span (same trace), and the returned context has the trigger's cancellation stripped (values preserved), so the spawned work stays in the trigger's trace but neither dies with the request nor leaks request cancellation into long-running jobs. Wrap the `go func()` body's first statements with it.
- **Infinite/blocking loops carry no span.** A span wrapping a `for {}` reconnect loop or a blocking `ListenAndServe` never ends and is never exported; every finite unit under it should carry its own span instead (per-connection, per-iteration). Exempt the loop itself; instrument the work units. Exception: `session.deoLoop` is **not** traced at all — it runs on a tight reconnect cadence and, with the DeoVR remote disabled, would otherwise emit an empty span every second; its per-packet work (`TrackSessionFromRemote`, `encodePacket`, `decodePacket`) still carries spans. (`server.StartServer` ends its setup span explicitly before serving.)
- Do not instrument `pkg/otel` itself (it *is* the tracing infrastructure) or the log-bridge shims.

### GORM convention

The backend uses **GORM v2 with the generics API** (`gorm.G[T](db)`); **stay as close to pure generics as possible**:

- Terminal result operations (`Find`/`First`/`Count`/`Create`/`Updates`/`Delete`/`Scan`) go through `gorm.G[T](db)…(ctx)`. Pass `ctx` to every generic call.
- The **only** place traditional `*gorm.DB` chaining is allowed is the composable builder helpers that must return `*gorm.DB` to be composed (`queryScenes`, `queryActors`, `availabilityFilter`, …). Wrap the result in generics at the terminal; do not let the chain escape beyond that.
- **No `FirstOrCreate`/`FirstOrInit`** — removed from the generics API and they hide the fetch-vs-create branch. Do it explicitly: `Find(ctx)` → `errors.Is(err, gorm.ErrRecordNotFound)` → `Create(ctx)`, preserving "create only the queried non-zero fields" semantics.
- **No `Save`** — removed from the generics API. Zero-PK ⇒ `Create`; set-PK full-row update (writing zero-valued fields) ⇒ `Updates` with `Select("*")`.
- Never mutate the shared pooled `*gorm.DB` from `models.GetCommonDB`; always go through generics clones (`gorm.G[T](db)` / `Session`) so concurrent goroutines don't share `Statement`/clause state. Beware that v2 chain methods mutate in place when a `*gorm.DB` isn't flagged for cloning — fork with `Session(&gorm.Session{})` before building divergent queries (see `countActorAvailability`/`QueryScenes`).
- `models.GetDB`/`models.GetCommonDB` return a **per-call `WithContext(ctx)` clone** of the pooled handle (never the raw handle). `WithContext` runs `Session(&Session{Context: ctx})`, which clones the Statement — so each caller gets an independent instance, the pooled handle is never mutated, and `otelgorm` parents its `gorm.*` spans on `Statement.Context`, nesting them under the caller's request/cron span (without it, every traditional chain — `.Where(...).First(&x)` etc. — exported orphaned root spans). This also makes SQL honour request cancellation. Always pass the real operation ctx, never `context.Background()`.
- The migration runner in `pkg/migrations` is **non-transactional** (matches legacy gormigrate `UseTransaction:false`); keep it that way — migration bodies write through the shared connection.

### Metrics / OTel metering

Background task runs, long-running operations, and library state are reported as OpenTelemetry **metrics**. These replace the former write-through whisper gauges (go-whisper is gone). `pkg/otel/metrics.go` only exposes the shared `Meter()` accessor (resolved from the global provider set up by the exporter resolution in `pkg/otel/setup.go`); no central metric registry exists. When you introduce code that is metric-worthy, record it with a dedicated instrument declared next to where it is used — don't add ad-hoc counters or a new metrics store.

- **Declare dedicated instruments in the file that records them.** With `. "github.com/xbapps/xbvr/pkg/otel"` imported (as for tracing), create package-level vars with a description, e.g.:
  ```go
  var (
      scrapeRunsCounter, _ = Meter().Int64Counter("xbvr.tasks.scrape.runs", metric.WithDescription("Number of scene scrape runs"))
      scrapeDuration, _    = Meter().Float64Histogram("xbvr.tasks.scrape.duration_seconds", metric.WithDescription("Duration of a scene scrape run in seconds"))
  )
  ```
  then record directly: `scrapeRunsCounter.Add(ctx, 1)` / `scrapeDuration.Record(ctx, secs)`. The recorder is a current-value gauge (`.Record`), a monotonic counter (`.Add`), or a distribution histogram (`.Record`). Include a `metric.WithDescription`.
- **Instruments are declared (package vars) at startup, never created lazily inside a function.** Package-var initialization registers every metric at zero before any work happens; runtime-only metrics (a task-run counter, HTTP transfer amount, …) start at 0, and DB-derived gauges are populated at startup via `tasks.RefreshLibraryMetrics` (called from `SetupCron`) and again after each rescan — don't record DB values only at the moment of change.
- **Guideline: record it when it is metric-worthy.** A background task or cron job run gets a run counter and, where a start time exists, a `duration_seconds` histogram; a batch operation records outcome counters (e.g. scenes scraped, previews generated/failed); persistent state that changes slowly (cache sizes, local file/scene totals) is a gauge. HTTP traffic is already counted once via `metricMiddleware` in `pkg/server/server.go` — don't add a second blanket request counter.
- **Naming:** new metrics are snake_case prefixed with `xbvr.` (e.g. `xbvr.tasks.scrape.runs`, `xbvr.cache.images_bytes`). The scene/library gauges replaced from whisper (`local_files_count`, `scenes_downloaded`, …) keep their original un-prefixed names for continuity — follow the `xbvr.` prefix for all *new* metrics.
- Metrics go through the same `ctx`-first convention and are emitted from request or task goroutines exactly like spans and log lines; do not record metrics from `pkg/otel` itself.

- New API surface goes through the existing resources in `pkg/api/`; adding an endpoint requires justification (both UIs share it).
- `GET /api/deovr/{scene-id}.json` serves the per-scene DeoVR single-video deeplink JSON (`DeoVRDeeplinkResource`, payload shared with `/deovr/{scene-id}` via `buildDeoScenePayload`). Auth: per-scene `?token=` (`config.DeoVRDeeplinkToken(sceneID)`, HMAC keyed by the player password hash) is accepted by `apiAuthMiddleware` on `/api/deovr/` paths only. Media URLs in the payload are based on `server.publicUrl` (Settings → Advanced) when set, else the request host; `XBVR_PUBLIC_URL` overrides and persists at startup.
- `/web/` serving is `web/fs.go` (embed + index.html fallback); auth is the shared `uiAuthMiddleware`/`apiAuthMiddleware` — no UI-specific auth code.

### HTTP routing (gin)

The HTTP layer is **gin v1.12** (`github.com/gin-gonic/gin`) as the single top-level router — go-restful, gorilla/mux and rs/cors are gone; there is no generated OpenAPI (`/api.json` was dropped). Everything is wired in `buildRouter` (`pkg/server/server.go`), which tests use directly:

- **Trailing-slash parity is a hard contract.** The previous go-restful stack served `/x` and `/x/` directly (no redirect). gin routes go through the `api.RR` registrar (`pkg/api/gin.go`), which dual-registers both forms; the engine keeps `RedirectTrailingSlash=false`. stdlib-parity routes (`/login`, `/mcp`, `/ui`, `/web`, media) stay slash-intolerant on purpose. `pkg/server/routes_golden_test.go` asserts the exact route table — update it when adding/removing routes.
- **Catch-all trap:** gin panics when a catch-all's parent node gains a `/` child. `/api/dms/file/:file-id` therefore has **no** slash twin — its `*filename` catch-all already serves `/file/<id>/…`. `RR` skips `*` paths automatically; never hand-add the twin.
- **Middleware layout:** `detachRequestCancelMiddleware` is the first middleware (strips client-disconnect cancellation from the request context — net/http cancels it when the connection dies, which would abort in-flight SQL and post-serve work; serving still stops on write errors), then `otelgin.Middleware("xbvr")` (roots every request's span tree; handler spans nest under it), then `requestHeaderAttributesMiddleware` (records every request header as a `http.request.header.*` attribute — lowercase, hyphens→underscores — on the root span; `Authorization` and `Cookie` values are masked to a 12-char prefix, cookie names stay visible), then `recoveryMiddleware`. `apiAuthMiddleware` guards `/api` (self-exempts `/api/dms/` and accepts the deeplink `?token=`); `/api/dms` is a separate group so streams skip gzip; `/deovr` + `/heresphere` sit outside `/api` with their own player-auth middleware; `/ui` + `/web` use `uiAuthMiddleware`; media (`/img`, `/imghm`, `/download`, `/myfiles`) intentionally have no auth. CORS is the hand-rolled outer `corsWrapper` (rs/cors `Default()` wire parity: preflight 204, allow headers only for GET/POST/HEAD).
- **Handler shape:** `func (i XResource) RegisterRoutes(g *gin.RouterGroup)` + handlers `func(c *gin.Context)` using `c.Param`/`c.Query`/`c.ShouldBindJSON`/`c.JSON`/`c.Status`; errors go through `api.APIError(c, status, err)` (plain-text body — both UIs read it with `res.text()`). `HandleMethodNotAllowed=true` keeps 405 parity.
- The root `/` redirects to `/login`; a valid existing session or successful login continues to `/web/`. `/ui/` serves the optional classic UI only when classic assets were included with the `legacy_ui` build tag.
