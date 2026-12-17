package server

import (
	"context"
	"fmt"
	"sort"
	"testing"
)

// expectedRoutes is the golden route table for the whole server, expressed as
// canonical (method, path) pairs WITHOUT the trailing-slash twins — the test
// expands those automatically. Paths here must match the routes the previous
// go-restful stack served (see the migration plan); both slash forms are
// served directly with no redirect.
var expectedRoutes = []struct{ method, path string }{
	// root + login
	{"GET", "/"},
	{"ANY", "/login"},
	// static SPA surfaces
	{"GET", "/ui"},
	{"GET", "/web"},
	{"ANY", "/ui/*filepath"},
	{"ANY", "/web/*filepath"},
	// media/proxy (no auth, catch-all keeps raw path)
	{"ANY", "/img/*rest"},
	{"ANY", "/imghm/*rest"},
	{"ANY", "/download/*rest"},
	{"ANY", "/myfiles/*rest"},

	// DeoVR / HereSphere player endpoints (outside /api)
	{"HEAD", "/deovr"}, {"GET", "/deovr"}, {"POST", "/deovr"},
	{"GET", "/deovr/:scene-id"}, {"POST", "/deovr/:scene-id"},
	{"GET", "/deovr/file/:file-id"}, {"POST", "/deovr/file/:file-id"},
	{"HEAD", "/heresphere"}, {"GET", "/heresphere"}, {"POST", "/heresphere"},
	{"GET", "/heresphere/:scene-id"}, {"POST", "/heresphere/:scene-id"},
	{"GET", "/heresphere/file/:file-id"}, {"POST", "/heresphere/file/:file-id"},

	// SceneResource
	{"GET", "/api/scene/filters"}, {"POST", "/api/scene/list"},
	{"GET", "/api/scene/search"}, {"GET", "/api/scene/searchfields"},
	{"POST", "/api/scene/create"}, {"POST", "/api/scene/delete"},
	{"POST", "/api/scene/toggle"},
	{"GET", "/api/scene/alternate_source/:scene-id"},
	{"GET", "/api/scene/:scene-id"},
	{"POST", "/api/scene/rate/:scene-id"},
	{"POST", "/api/scene/selectscript/:scene-id"},
	{"POST", "/api/scene/edit/:scene-id"},
	{"POST", "/api/scene/:scene-id/cuepoint"},
	{"DELETE", "/api/scene/:scene-id/cuepoint/:cuepoint-id"},
	{"DELETE", "/api/scene/:scene-id/preview"},

	// ActorResource
	{"GET", "/api/actor/filters"}, {"POST", "/api/actor/list"},
	{"POST", "/api/actor/toggle"}, {"GET", "/api/actor/countrylist"},
	{"GET", "/api/actor/akas/:actor-id"},
	{"GET", "/api/actor/colleagues/:actor-id"},
	{"GET", "/api/actor/extrefs/:actor-id"},
	{"GET", "/api/actor/:actor-id"},
	{"POST", "/api/actor/rate/:actor-id"},
	{"POST", "/api/actor/edit/:id"},
	{"POST", "/api/actor/edit_extrefs/:id"},
	{"POST", "/api/actor/setimage"}, {"DELETE", "/api/actor/delimage"},
	{"DELETE", "/api/actor/delete/:id"},

	// TaskResource
	{"GET", "/api/task/rescan"}, {"GET", "/api/task/rescan/:storage-id"},
	{"GET", "/api/task/scene-refresh"}, {"GET", "/api/task/clean-tags"},
	{"GET", "/api/task/scrape"}, {"POST", "/api/task/singlescrape"},
	{"GET", "/api/task/index"},
	{"GET", "/api/task/preview/generate"}, {"GET", "/api/task/preview/stop"},
	{"GET", "/api/task/preview/status"},
	{"GET", "/api/task/transcode/run"}, {"GET", "/api/task/transcode/stop"},
	{"GET", "/api/task/transcode/status"}, {"GET", "/api/task/transcode/queue"},
	{"GET", "/api/task/transcode/workers"},
	{"GET", "/api/task/transcode/scene/:scene-id"},
	{"GET", "/api/task/funscript/export-all"},
	{"GET", "/api/task/funscript/export-new"},
	{"GET", "/api/task/bundle/backup"}, {"POST", "/api/task/bundle/restore"},
	{"POST", "/api/task/scrape-javr"}, {"POST", "/api/task/scrape-tpdb"},
	{"GET", "/api/task/relink_alt_aource_scenes"}, // sic, misspelled
	{"GET", "/api/task/webhook/:webhook-name"},

	// ConfigResource
	{"GET", "/api/options/version-check"}, {"GET", "/api/options/mcp-token"},
	{"GET", "/api/options/transcoder-token"},
	{"POST", "/api/options/transcoder-token/regenerate"},
	{"GET", "/api/options/state"}, {"GET", "/api/options/state/activity"},
	{"GET", "/api/options/state/search"},
	{"GET", "/api/options/sites"}, {"PUT", "/api/options/sites/:site"},
	{"PUT", "/api/options/sites/subscribed/:site"},
	{"PUT", "/api/options/sites/limit_scraping/:site"},
	{"PUT", "/api/options/sites/scrape_stash/:site"},
	{"PUT", "/api/options/sites/toggle_field"},
	{"POST", "/api/options/scraper/force-site-update"},
	{"POST", "/api/options/scraper/delete-scenes"},
	{"GET", "/api/options/site/match_params/:site"},
	{"POST", "/api/options/site/save_match_params"},
	{"GET", "/api/options/storage"}, {"POST", "/api/options/storage"},
	{"PUT", "/api/options/storage"}, {"DELETE", "/api/options/storage/:storage-id"},
	{"PUT", "/api/options/interface/dlna"}, {"PUT", "/api/options/interface/deovr"},
	{"PUT", "/api/options/interface/web"}, {"PUT", "/api/options/interface/advanced"},
	{"PUT", "/api/options/funscripts"}, {"GET", "/api/options/funscripts/count"},
	{"DELETE", "/api/options/cache/reset/:cache"},
	{"GET", "/api/options/cache/transcode"}, {"DELETE", "/api/options/cache/transcode/:group"},
	{"PUT", "/api/options/previews"}, {"POST", "/api/options/previews/test"},
	{"PUT", "/api/options/transcoding"}, {"GET", "/api/options/transcoding/ffmpeg-info"},
	{"POST", "/api/options/task-schedule"},
	{"GET", "/api/options/cuepoints"},
	{"PUT", "/api/options/custom-sites/create"},
	{"GET", "/api/options/collector-config-list"},
	{"POST", "/api/options/save-collector-config"},
	{"DELETE", "/api/options/delete-collector-config"},

	// FilesResource
	{"POST", "/api/files/list"}, {"POST", "/api/files/match"},
	{"POST", "/api/files/unmatch"},
	{"GET", "/api/files/file/:file-id"}, {"DELETE", "/api/files/file/:file-id"},

	// PlaylistResource (base-path routes)
	{"GET", "/api/playlist"}, {"POST", "/api/playlist"},
	{"GET", "/api/playlist/:playlist_type"},
	{"PUT", "/api/playlist/:playlist-id"}, {"DELETE", "/api/playlist/:playlist-id"},

	// AkaResource
	{"GET", "/api/aka/list"}, {"POST", "/api/aka/create"},
	{"POST", "/api/aka/delete"}, {"GET", "/api/aka/:aka-id"},
	{"POST", "/api/aka/add"}, {"POST", "/api/aka/remove"},

	// TagGroupResource
	{"GET", "/api/tag_group/list"}, {"POST", "/api/tag_group/create"},
	{"POST", "/api/tag_group/delete"}, {"GET", "/api/tag_group/:tag-group-name"},
	{"POST", "/api/tag_group/add"}, {"POST", "/api/tag_group/remove"},
	{"POST", "/api/tag_group/rename"},

	// ExternalReference
	{"GET", "/api/extref/stashdb/apply_scene_rules"},
	{"GET", "/api/extref/stashdb/match_akas"},
	{"GET", "/api/extref/stashdb/update_performer_data"},
	{"GET", "/api/extref/stashdb/run_all"},
	{"GET", "/api/extref/stashdb/refresh_performer/:performerid"},
	{"GET", "/api/extref/stashdb/link2scene/:scene-id/:stashdb-id"},
	{"GET", "/api/extref/stashdb/search/:scene-id"},
	{"GET", "/api/extref/stashdb/link2actor/:actor-id/:stashdb-id"},
	{"GET", "/api/extref/stashdb/searchactor/:actor-id"},
	{"GET", "/api/extref/generic/scrape_all"},
	{"GET", "/api/extref/generic/scrape_by_site/:site-id"},
	{"POST", "/api/extref/generic/scrape_single"},
	{"POST", "/api/extref/edit_link"},
	{"DELETE", "/api/extref/delete_extref"},
	{"DELETE", "/api/extref/delete_extref_source"},
	{"DELETE", "/api/extref/delete_extref_source_links/all"},
	{"DELETE", "/api/extref/delete_extref_source_links/keep_manual"},

	// BackupResource (base-path routes)
	{"GET", "/api/backup"}, {"POST", "/api/backup"}, {"DELETE", "/api/backup/:name"},

	// DeoVRDeeplinkResource
	{"GET", "/api/deovr/:scene-file"},

	// TelemetryResource
	{"PUT", "/api/telemetry/playback/:session-id/:chunk-id"},
	{"POST", "/api/telemetry/playback/:session-id/finalize"},

	// TranscoderResource — bearer-token pull API, outside apiAuth.
	{"POST", "/api/transcoder/claim"},
	{"POST", "/api/transcoder/jobs/:id/progress"},
	{"POST", "/api/transcoder/jobs/:id/complete"},
	{"POST", "/api/transcoder/jobs/:id/fail"},
	{"POST", "/api/transcoder/jobs/:id/preview"},
	{"GET", "/api/transcoder/scene/:scene-id/file"},

	// DMSResource — /file/:file-id intentionally has NO trailing-slash twin:
	// the catch-all serves that form (gin forbids a "/" child next to a
	// catch-all). heatmap/preview get twins like every other route.
	{"GET", "/api/dms/file/:file-id"},
	{"GET", "/api/dms/file/:file-id/*filename"},
	{"GET", "/api/dms/heatmap/:file-id"},
	{"GET", "/api/dms/preview/:scene-id"},
	{"HEAD", "/api/dms/preview/:scene-id"},
}

// anyMethods is gin's RouterGroup.Any expansion (CONNECT/TRACE included).
var anyMethods = []string{
	"GET", "POST", "PUT", "PATCH", "HEAD", "OPTIONS", "DELETE", "CONNECT", "TRACE",
}

// routesWithSlashTwins returns true for restful-derived routes, which serve
// both slash forms directly (dual registration). The stdlib-parity routes
// (/login, /ui, /web, media catch-alls) are slash-intolerant.
func routesWithSlashTwins(path string) bool {
	switch path {
	case "/", "/login", "/ui", "/web",
		"/ui/*filepath", "/web/*filepath",
		"/img/*rest", "/imghm/*rest", "/download/*rest", "/myfiles/*rest",
		"/api/dms/file/:file-id", "/api/dms/file/:file-id/*filename":
		return false
	}
	return true
}

// TestGoldenRouteTable asserts the built router registers exactly the
// expected route set — the previous go-restful surface, with every
// restful-derived route present in both trailing-slash forms.
func TestGoldenRouteTable(t *testing.T) {
	r := buildRouter(context.Background(), "golden-test")

	// Build the expected full set, expanding ANY and slash twins.
	want := map[string]bool{}
	for _, e := range expectedRoutes {
		methods := []string{e.method}
		if e.method == "ANY" {
			methods = anyMethods
		}
		for _, m := range methods {
			want[m+" "+e.path] = true
			if e.method != "ANY" && routesWithSlashTwins(e.path) {
				want[m+" "+e.path+"/"] = true
			}
		}
	}

	got := map[string]bool{}
	for _, ri := range r.Routes() {
		got[ri.Method+" "+ri.Path] = true
	}

	var missing, extra []string
	for k := range want {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	for k := range got {
		if !want[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("route table mismatch:\nMISSING (expected, not registered):\n%v\nEXTRA (registered, not expected):\n%v",
			fmt.Sprintf("%d %v", len(missing), missing), fmt.Sprintf("%d %v", len(extra), extra))
	}
}
