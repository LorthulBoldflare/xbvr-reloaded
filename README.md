# XBVR Reloaded
### The ultimate tool for managing your VR porn library.


## Features

- Automatically match title, tags, cast, cover image, and more to your videos
- Native and aggregator-backed scrapers for major VR studios; see **Options → Scrapers** for the current installed list
- Directly supports DeoVR and HereSphere VR players via API
- Built-in DLNA streaming server compatible with popular VR players (Pigasus, Skybox, Mobile Station VR)
- A modern React UI with embedded WebXR playback and light/dark themes; the classic Vue UI can be included in legacy builds
- Browse your content by cast, site, tags, and release date
- Available for Windows, macOS, Linux (including ARM builds for RaspberryPi)

## XBVR vs XBVR Reloaded

XBVR Reloaded is a fork of [XBVR](https://github.com/xbapps/xbvr), currently under active development. The XBVR column describes the [upstream fork point `adfe592`](https://github.com/xbapps/xbvr/commit/adfe592ba0ec745befb72209f4a9ceb13d6638b3) from July 3, 2026, not later upstream development. Legend: ✅ full support · 🟡 partial · ❌ not available.

| Feature | XBVR | XBVR Reloaded | Difference explained |
|---------|:----:|:-------------:|----------------------|
| Scene scrapers for major VR sites | ✅ | ✅ | No difference |
| DeoVR / HereSphere player API support | ✅ | ✅ | No difference |
| Built-in DLNA streaming server | ✅ | ✅ | No difference |
| Content bundle backup & restore | ✅ | ✅ | No difference |
| **Correct file creation dates on macOS** | ❌ | ✅ | XBVR trusted the filesystem birth time blindly and could store epoch dates (1 Jan 1970) on macOS; Reloaded validates the birth time, falls back to the modification time, and repairs previously stored bad timestamps on rescan |
| Video preview generation | 🟡 | ✅ | XBVR's pipeline is rudimentary; Reloaded adds a proper job queue with live progress and stop control, GPU hardware acceleration (NVENC, QSV, VAAPI, AMF, Vulkan; VideoToolbox opt-in), and deletion of individual scene previews |
| MCP (Model Context Protocol) endpoint | ❌ | ✅ | LLM/AI clients can trigger `rescan_storage`, `scrape_scene`, `generate_previews`, and `match_file` via `/mcp` (see below) |
| Encrypted bundle export | ❌ | ✅ | Credentials in exported bundles are encrypted with a user-supplied password |
| Bundle validation on restore | ❌ | ✅ | Malformed bundles are rejected with HTTP 400 before any data is imported |
| Scene metadata sync & smarter matching | 🟡 | ✅ | Duration sorting support in metadata sync and apostrophe-tolerant title matching |
| Scene sorting options | 🟡 | ✅ | Reloaded adds duration sorting, with unknown durations always last. "File added date" uses the oldest existing video/script file creation time, while `file_added_desc/asc` rank scenes by the newest video file creation time with fileless scenes last; `file_added_desc` is the modern UI default |
| SSRF protection on outbound URLs | ❌ | ✅ | User-supplied URLs are validated at config and request time; scraped outbound URLs are sanitized and secrets masked in the UI |
| Server & protocol hardening | ❌ | ✅ | HTTP server, session handling, DLNA/UPnP/SSDP services, and binary downloads hardened; session management was centralized with structured request-based auth/audit logging |
| Database & UI performance | ❌ | ✅ | Connection pooling, query batching, index/auth state caching, additional DB indexes, and route-level code splitting, plus actor-list rating aggregation limited to the current page and image-proxy disk-cache bypass for transient contexts |
| Self-contained binary | ❌ | ✅ | Release migration data is bundled into the binary via `go:embed` |
| **Modern React web UI** | ❌ | ✅ | A modern UI at `/web/` (React 18 + TypeScript + Tailwind) with a collapsible sidebar, full-page scene details and Edit mode, tile actions, unmatched files in the scene grid, and keyboard shortcuts for scene and actor workflows. The classic UI at `/ui/` is optional and requires a `legacy_ui` build |
| Embedded WebXR video player | ❌ | ✅ | Direct immersive VR and AR playback from scene cards and scene/file players, with projection handling, in-headset controls, resume state, configurable quality/performance behavior, diagnostics, and AR transparency controls |
| Actor availability filtering | ❌ | ✅ | Any / Available right now / Downloaded / Not downloaded presets on the actor list, filtered server-side against live scene availability, with per-preset counts |
| Webhooks for external imports | ❌ | ✅ | Configurable "trigger external import" / "refresh external import" webhooks (method, URL, custom headers) in Options → Storage, fired server-side so headers never reach the browser, one click away in the sidebar Actions menu |
| DeoVR per-scene deeplinks | ❌ | ✅ | `GET /api/deovr/{scene-id}.json` serves a single-scene DeoVR payload behind a scene-scoped HMAC token (rotates with the player credentials), powering an "Open in DeoVR" link on the scene page |
| Scraper robustness | 🟡 | ✅ | SLR cuepoint extraction tolerates both API payload variants, re-scrapes import new cuepoints without clobbering HereSphere tracks, and scenes flagged needs_update bypass the scheduled-scrape limit |
| Automatic pre-migration database backups | ❌ | ✅ | Reloaded snapshots SQLite or MySQL before startup migrations and stops rather than migrate without a successful backup; backups can also be managed through the API and modern UI |
| OpenTelemetry observability | ❌ | ✅ | Context-aware traces, metrics, and structured logs cover HTTP, database, scraper, task, migration, session, and background work, with console, file, OTLP, or disabled exporters |
| UI polish | ❌ | ✅ | Confirmation dialogs, accessibility and responsive-modal improvements, and token-driven light/dark themes. The saved theme initially follows the system preference; the modern UI applies it before first paint |
| Architecture, reliability & observability | 🟡 | ✅ | Reloaded includes Gin-based routing, GORM v2, polling instead of the WebSocket/WAMP activity stack, context-aware background and database work, structured logging, OpenTelemetry, and startup backup protection |

## Download

Currently only [source code](https://github.com/LorthulBoldflare/xbvr-reloaded) is available.

On startup, XBVR looks for the `ffmpeg` and `ffprobe` executables on `PATH` and in common installation locations. If either is missing, XBVR attempts to download the pinned ffbinaries 4.2.1 build into the application data directory. Download failure does not prevent startup, but features requiring the missing executable remain unavailable. A system ffmpeg with NVENC, QSV, VAAPI, AMF, or Vulkan support enables GPU-accelerated preview generation. VideoToolbox on macOS is opt-in through `XBVR_PREVIEW_VIDEOTOOLBOX=1`.

## Quick Start

Once launched, open the modern UI at `http://127.0.0.1:9999/web/`.

Go to **Options → Scrapers**, enable the desired sites, and select **Run enabled scrapers** to populate the scene metadata library. Go to **Options → Storage**, add each folder containing media, and then select **Rescan all folders**.

When scanning is complete, your media is available in the web UI and through the DLNA server. DeoVR and HereSphere can use `http://<server>:9999/deovr` and `http://<server>:9999/heresphere`; player credentials are configured under **Options → Authentication**.

Enjoy!


## Development

Install [Mise](https://mise.jdx.dev/) and a C compiler toolchain (Xcode Command Line Tools on macOS, build-essential on Debian/Ubuntu, or MinGW-w64 on Windows). Mise installs the versions pinned in `mise.toml`: Go 1.27.4, Node 26.13.1, Yarn 1.22.22, and FFmpeg 9.0.1.

```sh
git clone https://github.com/LorthulBoldflare/xbvr-reloaded.git
cd xbvr-reloaded
mise install
mise run build
./bin/xbvr
```

`mise run build` builds and embeds the modern React UI and writes `bin/xbvr`. The classic Vue UI is optional: run `mise run ui` and then compile with `go build -tags=legacy_ui -o bin/xbvr main.go` to include it (`web/dist` must also exist). Development watchers use `mise run dev` and additionally require [`air`](https://github.com/air-verse/air).

### Application data

By default, XBVR stores data in the platform-specific user configuration directory selected by `go-appdir`, including the SQLite database at `<app-dir>/main.db` and downloaded tools at `<app-dir>/bin`. Use `XBVR_APPDIR` or `--app_dir` to choose another directory. `--localstorage` stores data beside the executable.

### How To

#### Add specific filter to DeoVR

- On the XBVR scenes page, create a filter (cast, site, tags, etc.) and sort order, then create a saved search and enable **Use as DeoVR list**.
- The saved search will then appear inside DeoVR.

#### Keyboard shortcuts

The modern UI suppresses shortcuts while focus is in an input or an overlay is open.

| Scope | Shortcut | Action |
|-------|----------|--------|
| Global | `?` | Open Quick Find |
| Scene page | `o` / `p` | Previous / next scene |
| Scene page | `e` | Edit scene |
| Scene page | `f` / `w` / `Shift+W` / `t` | Toggle favourite / watchlist / watched / trailer list |
| Scene page | `0` | Clear rating |
| Scene page | `←` / `→` | Previous / next gallery image |
| Scene page | `Esc` | Cancel editing or leave the page |
| Actor list | `o` / `←`, `p` / `→` | Previous / next page |
| Actor details | `o` / `p` | Previous / next actor |
| Actor details | `←` / `→` | Previous / next gallery image |
| Actor details | `f` / `w` / `e` / `s` / `0` | Favourite / watchlist / edit / StashDB search / clear rating |

The optional classic UI retains its original details-pane and file-match-pane shortcuts.

#### Command-line arguments and environment variables
| Command line parameter | Environment Variable | Type | Description |
|------------------------|--------------|------|-------------|
| `--localstorage` | | Boolean | Store application data beside the executable |
|	`--app_dir` | `XBVR_APPDIR` | String | Application data directory |
|	`--cache_dir` | `XBVR_CACHEDIR` | String | Temporary cache directory |
|	`--imgproxy_dir` | `XBVR_IMAGEPROXYDIR` | String | Image-proxy cache directory |
|	`--search_dir` | `XBVR_SEARCHDIR` | String | Search-index directory |
|	`--preview_dir` | `XBVR_VIDEOPREVIEWDIR` | String | Generated video-preview directory |
|	`--scripts_heatmap_dir` | `XBVR_SCRIPTHEATMAPDIR` | String | Script-heatmap directory |
|	`--myfiles_dir` | `XBVR_MYFILESDIR` | String | Directory for user content served through `/myfiles` |
|	`--database_url` | `DATABASE_URL` | String | Database URL or path override |
|	`--web_port` | `XBVR_WEB_PORT` | Integer | Web port override; the default is 9999 |
|	`--db_connection_pool_size` | `DB_CONNECTION_POOL_SIZE` | Integer | Maximum open database connections when greater than zero |
|	`--concurrent_scrapers` | `CONCURRENT_SCRAPERS` | Integer | Maximum concurrent scrapers; the default is 9999 |
| | `UI_USERNAME` | String | Environment-only UI/API authentication username |
| | `UI_PASSWORD` | String | Environment-only UI/API authentication password |
| | `XBVR_NO_API_AUTH` | Boolean | Disable API-route authentication while UI authentication remains enabled |
| | `XBVR_PUBLIC_URL` | String | Public HTTP(S) base URL used in DeoVR deeplinks |
| | `DEBUG` | Boolean | Serve frontend files from local `dist` directories |
| | `DEBUG_REQUESTS` | Boolean | Enable HTTP request logging |
| | `DEBUG_SQL` | Boolean | Enable SQL debugging |
| | `XBVR_PREVIEW_VIDEOTOOLBOX` | Boolean | Opt in to VideoToolbox preview acceleration on macOS |

XBVR loads environment variables from a `.env` file in the working directory. Player credentials are separate from `UI_USERNAME`/`UI_PASSWORD` and are managed under **Options → Authentication**.

#### MCP (Model Context Protocol) endpoint

XBVR exposes an MCP endpoint (Streamable HTTP transport) at `/mcp` on the web port, so LLM clients can trigger common maintenance tasks. Available tools:

| Tool | Description |
|------|-------------|
| `rescan_storage` | Rescan all storage folders (same as Options → Storage → "Rescan all folders") |
| `scrape_scene` | Scrape a single scene from its URL and store it (same as Options → Create/Import scene → "Scrape a scene", including confirming the scene detail popup). Arguments: `url` (required), `scene_id` (only for wetvr.com scenes). Returns the scene-id determined by the scraper; if the scene is already present, its scene-id is returned. If the scene could not be scraped, the call fails with an error describing why. Note: scraping a new scene can take tens of seconds. |
| `generate_previews` | Start generating video preview clips (same as Options → Previews) |
| `match_file` | Match a file on disk to a scraped scene (same as **Match** under **Options → Files**, but without fuzzy matching). Arguments: `filename` (exact filename on disk), `scene_id` (as returned by `scrape_scene`). Both must match exactly one record; the file must exist on disk and must not be matched to a different scene. Typical workflow: `scrape_scene` → download the file → `rescan_storage` → `match_file`. |

**Authentication:** the MCP endpoint is only served when UI authentication is enabled (`UI_USERNAME`/`UI_PASSWORD` set); otherwise `/mcp` is not registered. Requests must send an `Authorization: Bearer <token>` header. The token is derived from the UI credentials (a keyed hash, not the raw username/password) and is shown under **Options → Authentication → MCP access**. It remains valid until the UI username or password changes. `XBVR_NO_API_AUTH` does not disable MCP token authentication.

Example client configuration:

```json
{
  "mcpServers": {
    "xbvr": {
      "url": "http://localhost:9999/mcp",
      "headers": {
        "Authorization": "Bearer <token from Options → Authentication>"
      }
    }
  }
}
```
