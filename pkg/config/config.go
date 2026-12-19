package config

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/creasty/defaults"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/gorm"
)

type WebhookConfig struct {
	Method  string `default:"GET" json:"method"`
	URL     string `default:"" json:"url"`
	Headers string `default:"" json:"headers"`
}

type WebhooksConfig struct {
	TriggerExternalImport WebhookConfig `json:"trigger_external_import"`
	RefreshExternalImport WebhookConfig `json:"refresh_external_import"`
}

type CronSchedule struct {
	Enabled         bool `default:"true" json:"enabled"`
	HourInterval    int  `json:"hourInterval"`
	UseRange        bool `default:"false" json:"useRange"`
	MinuteStart     int  `default:"0" json:"minuteStart"`
	HourStart       int  `default:"0" json:"hourStart"`
	HourEnd         int  `default:"23" json:"hourEnd"`
	RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
}

type ObjectConfig struct {
	Server struct {
		BindAddress string `default:"0.0.0.0" json:"bindAddress"`
		Port        int    `default:"9999" json:"port"`
		// PublicURL is the externally reachable base URL of this instance
		// (e.g. https://my.xbvr.reloaded), used to build DeoVR deep links.
		// Empty = feature off; XBVR_PUBLIC_URL overrides at startup.
		PublicURL string `default:"" json:"publicUrl"`
	} `json:"server"`
	Security struct {
		Username string `default:"" json:"username"`
		Password string `default:"" json:"password"`
		// TranscoderToken is the bearer accepted by /api/transcoder. Random,
		// independent of UI/MCP credentials; generated on first empty load
		// and only rotated via Options → Generate new.
		TranscoderToken string `default:"" json:"transcoderToken"`
	} `json:"security"`
	Web struct {
		TagSort              string `default:"by-tag-count" json:"tagSort"`
		SceneHidden          bool   `default:"true" json:"sceneHidden"`
		SceneWatchlist       bool   `default:"true" json:"sceneWatchlist"`
		SceneFavourite       bool   `default:"true" json:"sceneFavourite"`
		SceneWishlist        bool   `default:"true" json:"sceneWishlist"`
		SceneWatched         bool   `default:"false" json:"sceneWatched"`
		SceneEdit            bool   `default:"false" json:"sceneEdit"`
		SceneDuration        bool   `default:"false" json:"sceneDuration"`
		SceneCuepoint        bool   `default:"true" json:"sceneCuepoint"`
		ShowHspFile          bool   `default:"true" json:"showHspFile"`
		ShowSubtitlesFile    bool   `default:"true" json:"showSubtitlesFile"`
		SceneTrailerlist     bool   `default:"true" json:"sceneTrailerlist"`
		ShowScriptHeatmap    bool   `default:"true" json:"showScriptHeatmap"`
		ShowAllHeatmaps      bool   `default:"false" json:"showAllHeatmaps"`
		ShowOpenInNewWindow  bool   `default:"true" json:"showOpenInNewWindow"`
		UpdateCheck          bool   `default:"true" json:"updateCheck"`
		IsAvailOpacity       int    `default:"40" json:"isAvailOpacity"`
		SceneCardAspectRatio string `default:"1:1" json:"sceneCardAspectRatio"`
		SceneCardScaleToFit  bool   `default:"true" json:"sceneCardScaleToFit"`
		ActorCardAspectRatio string `default:"1:1" json:"actorCardAspectRatio"`
		ActorCardScaleToFit  bool   `default:"true" json:"actorCardScaleToFit"`
	} `json:"web"`
	Advanced struct {
		ShowInternalSceneId          bool      `default:"false" json:"showInternalSceneId"`
		ShowHSPApiLink               bool      `default:"false" json:"showHSPApiLink"`
		ShowSceneSearchField         bool      `default:"false" json:"showSceneSearchField"`
		StashApiKey                  string    `default:"" json:"stashApiKey"`
		ScraperProxy                 string    `default:"" json:"scraperProxy"`
		ScrapeActorAfterScene        bool      `default:"true" json:"scrapeActorAfterScene"`
		UseImperialEntry             bool      `default:"false" json:"useImperialEntry"`
		ProgressTimeInterval         int       `default:"15" json:"progressTimeInterval"`
		LinkScenesAfterSceneScraping bool      `default:"true" json:"linkScenesAfterSceneScraping"`
		UseAltSrcInFileMatching      bool      `default:"true" json:"useAltSrcInFileMatching"`
		UseAltSrcInScriptFilters     bool      `default:"true" json:"useAltSrcInScriptFilters"`
		AutoLimitScraping            bool      `default:"true" json:"autoLimitScraping"`
		IgnoreReleasedBefore         time.Time `json:"ignoreReleasedBefore"`
		// BackupRetentionDays is how many days app-created database backups
		// are kept before automatic cleanup removes them. 0 disables cleanup.
		BackupRetentionDays int `default:"7" json:"backupRetentionDays"`
	} `json:"advanced"`
	Funscripts struct {
		ScrapeFunscripts bool `default:"false" json:"scrapeFunscripts"`
	} `json:"funscripts"`
	Vendor struct {
		TPDB struct {
			ApiToken string `default:"" json:"apiToken"`
		} `json:"tpdb"`
	} `json:"vendor"`
	Interfaces struct {
		DLNA struct {
			Enabled      bool     `default:"true" json:"enabled"`
			ServiceName  string   `default:"XBVR" json:"serviceName"`
			ServiceImage string   `default:"default" json:"serviceImage"`
			AllowedIP    []string `default:"[]" json:"allowedIp"`
		} `json:"dlna"`
		DeoVR struct {
			Enabled        bool   `default:"true" json:"enabled"`
			AuthEnabled    bool   `default:"false" json:"auth_enabled"`
			RenderHeatmaps bool   `default:"false" json:"render_heatmaps"`
			TrackWatchTime bool   `default:"true" json:"track_watch_time"`
			RemoteEnabled  bool   `default:"false" json:"remote_enabled"`
			Username       string `default:"" json:"username"`
			Password       string `default:"" json:"password"`
		} `json:"deovr"`
		Heresphere struct {
			AllowFileDeletes        bool `default:"false" json:"allow_file_deletes"`
			AllowRatingUpdates      bool `default:"false" json:"allow_rating_updates"`
			AllowFavoriteUpdates    bool `default:"false" json:"allow_favorite_updates"`
			AllowHspData            bool `default:"false" json:"allow_hsp_data"`
			AllowTagUpdates         bool `default:"false" json:"allow_tag_updates"`
			AllowCuepointUpdates    bool `default:"false" json:"allow_cuepoint_updates"`
			AllowWatchlistUpdates   bool `default:"false" json:"allow_watchlist_updates"`
			MultitrackCuepoints     bool `default:"true" json:"multitrack_cuepoints"`
			MultitrackCastCuepoints bool `default:"true" json:"multitrack_cast_cuepoints"`
			RetainNonHSPCuepoints   bool `default:"true" json:"retain_non_hsp_cuepoints"`
		} `json:"heresphere"`
		Players struct {
			VideoSortSeq    string `default:"" json:"video_sort_seq"`
			ScriptSortSeq   string `default:"" json:"script_sort_seq"`
			SubtitleSortSeq string `default:"" json:"subtitle_sort_seq"`
		} `json:"players"`
	} `json:"interfaces"`
	Library struct {
		Preview struct {
			Enabled       bool    `default:"true" json:"enabled"`
			StartTime     int     `default:"10" json:"startTime"`
			SnippetLength float64 `default:"0.4" json:"snippetLength"`
			SnippetAmount int     `default:"20" json:"snippetAmount"`
			Resolution    int     `default:"400" json:"resolution"`
			ExtraSnippet  bool    `default:"false" json:"extraSnippet"`
		} `json:"preview"`
		Transcoding struct {
			// TargetDevice is one of models.TranscodeTargets().Device
			// (metaquest2_high / metaquest2_medium / metaquest2_low /
			// metaquest3) and drives both the per-file candidate
			// classification and the cron/on-match transcode output profile.
			// Transcoding is always enabled (classification + manual
			// transcodes work regardless); this selects the default device.
			TargetDevice string `default:"metaquest3" json:"targetDevice"`
			// TranscodeOnMatch, when enabled, enqueues a transcode for a
			// freshly-matched file if it is a red/orange candidate (duplicate
			// transcodes are skipped by the output-exists check).
			TranscodeOnMatch bool `default:"true" json:"transcodeOnMatch"`
			// IgnoreAlpha drops an alpha PLANE (ffprobe pix_fmt yuva*)
			// during transcode, treating the source as opaque on the fast
			// nv12/p010le path. When false such stream-alpha sources need
			// an alpha-capable HEVC encoder (no mainstream build has one),
			// otherwise they are skipped with a clear reason. Sources with
			// alpha PACKED INSIDE the frame (SLR passthrough/mkx filename
			// markers over plain yuv420p streams) keep their alpha in-frame
			// regardless of this setting — the scaler preserves the packing.
			IgnoreAlpha bool `default:"false" json:"ignoreAlpha"`
			// Scaler selects the software downscale filter used when the plan
			// reduces resolution (the `flags=` value passed to the scale
			// filter). Use one of the values in TranscodeScalers() (e.g.
			// "lanczos" / "bilinear"). Defaults to "lanczos".
			Scaler string `default:"lanczos" json:"scaler"`
			// Concurrency is the number of ffmpeg transcodes to run in
			// parallel. A hardware HEVC encoder is usually a single
			// fixed-function engine, so parallel jobs divide its throughput
			// rather than adding to it (measured on an AMD VCN: two
			// concurrent 8K transcodes at ~0.52x each, same aggregate as one
			// at ~1.03x, but the first file takes twice as long). 1 is
			// therefore the default; raise it where the encoder services
			// several sessions at once (Apple VideoToolbox) or when encoding
			// falls back to software libx265, which can use spare CPU cores.
			Concurrency int `default:"1" json:"concurrency"`
			// AutoLaunch starts a local xbvr-transcoder when none is connected.
			AutoLaunch bool `default:"true" json:"autoLaunch"`
		} `json:"transcoding"`
	} `json:"library"`
	Cron struct {
		RescrapeSchedule struct {
			Enabled         bool `default:"true" json:"enabled"`
			HourInterval    int  `default:"12" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"rescrapeSchedule"`
		RescanSchedule struct {
			Enabled         bool `default:"true" json:"enabled"`
			HourInterval    int  `default:"2" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"rescanSchedule"`
		PreviewSchedule struct {
			Enabled         bool `default:"false" json:"enabled"`
			HourInterval    int  `default:"2" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"previewSchedule"`
		TranscodeSchedule struct {
			Enabled         bool `default:"false" json:"enabled"`
			HourInterval    int  `default:"2" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"transcodeSchedule"`
		ActorRescrapeSchedule struct {
			Enabled         bool `default:"false" json:"enabled"`
			HourInterval    int  `default:"12" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"actorRescrapeSchedule"`
		StashdbRescrapeSchedule struct {
			Enabled         bool `default:"false" json:"enabled"`
			HourInterval    int  `default:"12" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"stashdbRescrapeSchedule"`
		LinkScenesSchedule struct {
			Enabled         bool `default:"false" json:"enabled"`
			HourInterval    int  `default:"12" json:"hourInterval"`
			UseRange        bool `default:"false" json:"useRange"`
			MinuteStart     int  `default:"0" json:"minuteStart"`
			HourStart       int  `default:"0" json:"hourStart"`
			HourEnd         int  `default:"23" json:"hourEnd"`
			RunAtStartDelay int  `default:"0" json:"runAtStartDelay"`
		} `json:"linkScenesSchedule"`
	} `json:"cron"`
	Storage struct {
		MatchOhash bool     `default:"false" json:"match_ohash"`
		VideoExt   []string `json:"video_ext"`
	} `json:"storage"`
	Webhooks        WebhooksConfig `json:"webhooks"`
	ScraperSettings struct {
		TMWVRNet struct {
			TmwMembersDomain string `default:"members.tmwvrnet.com" json:"tmwMembersDomain"`
		} `json:"tmwvrnet"`
		Javr struct {
			JavrScraper string `default:"javdatabase" json:"javrScraper"`
		} `json:"javr"`
	} `json:"scraper_settings"`
}

var (
	Config                   ObjectConfig
	RecentIPAddresses        []string
	ForbiddenVideoExtensions = []string{".funscript", ".cmscript", ".hsp", ".srt", ".ssa", ".ass"}
	DefaultVideoExtensions   = []string{".mp4", ".avi", ".wmv", ".mpeg4", ".mov", ".mkv"}
)

func LoadConfig(ctx context.Context) {
	db, _ := models.GetDB(ctx)

	var obj models.KV
	obj, err := gorm.G[models.KV](db).Where("`key` = ?", "config").First(ctx)
	if err == nil {
		raw := obj.Value
		if err := json.Unmarshal([]byte(raw), &Config); err != nil {
			slog.ErrorContext(ctx, "Failed to load config from database", "error", err)
		}
		// Bool defaults from struct tags only apply via defaults.Set (init).
		// An older config row without autoLaunch unmarshals as false; treat a
		// missing key as the intended default (on).
		if !strings.Contains(raw, `"autoLaunch"`) {
			Config.Library.Transcoding.AutoLaunch = true
		}
		if common.WebPort != 0 && common.WebPort != Config.Server.Port {
			Config.Server.Port = common.WebPort
			SaveConfig(ctx)
		}
	}

	// Env override: a non-empty XBVR_PUBLIC_URL wins over the stored config,
	// mirroring the XBVR_WEB_PORT handling above. Applied to the in-memory
	// config unconditionally so deep links work on first boot, but only
	// persisted when a config row already exists: LoadConfig runs before
	// migrations, so writing with no row present would hit a missing kvs
	// table (KV.Save log.Fatals on failure). The value persists via the
	// first real options save, or on the next boot once the row exists.
	// Removing the env var later keeps the last persisted value.
	if common.EnvConfig.PublicURL != "" {
		if normalized := NormalizePublicURL(ctx, common.EnvConfig.PublicURL); normalized != Config.Server.PublicURL {
			Config.Server.PublicURL = normalized
			if err == nil {
				SaveConfig(ctx)
			}
		}
	}
}

// NormalizePublicURL trims whitespace and trailing slashes from the
// configured public base URL and requires an absolute http(s) URL. Anything
// else — including a bare scheme like "https://" — normalizes to ""
// (feature off) rather than half-enabling it with a broken base URL.
func NormalizePublicURL(ctx context.Context, s string) string {
	s = strings.TrimRight(strings.TrimSpace(s), "/")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return s
}

func SaveConfig(ctx context.Context) {
	data, err := json.Marshal(Config)
	if err == nil {
		obj := models.KV{Key: "config", Value: string(data)}
		obj.Save(ctx)
		slog.InfoContext(ctx, "Saved config")
	}
}

// RedactedSecret is the placeholder returned by the state endpoint in place
// of real secret values. Save handlers must treat it as "unchanged".
const RedactedSecret = "***"

// RedactSecrets masks credential fields on a config copy before it is sent
// to API clients, so the state endpoint does not expose API tokens or
// password hashes.
func RedactSecrets(ctx context.Context, c *ObjectConfig) {
	if c.Advanced.StashApiKey != "" {
		c.Advanced.StashApiKey = RedactedSecret
	}
	if c.Vendor.TPDB.ApiToken != "" {
		c.Vendor.TPDB.ApiToken = RedactedSecret
	}
	if c.Interfaces.DeoVR.Password != "" {
		c.Interfaces.DeoVR.Password = RedactedSecret
	}
	if c.Security.Password != "" {
		c.Security.Password = RedactedSecret
	}
	if c.Security.TranscoderToken != "" {
		c.Security.TranscoderToken = RedactedSecret
	}
}

func init() {
	defaults.Set(&Config)
	RecentIPAddresses = []string{}
}
