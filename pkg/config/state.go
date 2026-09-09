package config

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	"gorm.io/gorm"
)

type ObjectState struct {
	Server struct {
		BoundIP []string `json:"bound_ip"`
	} `json:"server"`
	Migration struct {
		IsRunning bool   `json:"is_running"`
		Current   string `json:"current"`
		Total     int    `json:"total"`
		Progress  int    `json:"progress"`
		Message   string `json:"message"`
	} `json:"migration"`
	Web struct {
		TagSort              string `json:"tagSort"`
		SceneHidden          bool   `json:"sceneHidden"`
		SceneWatchlist       bool   `json:"sceneWatchlist"`
		SceneFavourite       bool   `json:"sceneFavourite"`
		SceneWishlist        bool   `json:"sceneWishlist"`
		SceneWatched         bool   `json:"sceneWatched"`
		SceneEdit            bool   `json:"sceneEdit"`
		SceneDuration        bool   `json:"sceneDuration"`
		SceneCuepoint        bool   `json:"sceneCuepoint"`
		ShowHspFile          bool   `json:"showHspFile"`
		ShowSubtitlesFile    bool   `json:"showSubtitlesFile"`
		SceneTrailerlist     bool   `json:"sceneTrailerlist"`
		ShowScriptHeatmap    bool   `json:"showScriptHeatmap"`
		ShowAllHeatmaps      bool   `json:"showAllHeatmaps"`
		ShowOpenInNewWindow  bool   `json:"showOpenInNewWindow"`
		UpdateCheck          bool   `json:"updateCheck"`
		IsAvailOpacity       int    `json:"isAvailOpacity"`
		SceneCardAspectRatio string `json:"sceneCardAspectRatio"`
		SceneCardScaleToFit  bool   `json:"sceneCardScaleToFit"`
		ActorCardAspectRatio string `json:"actorCardAspectRatio"`
		ActorCardScaleToFit  bool   `json:"actorCardScaleToFit"`
	} `json:"web"`
	DLNA struct {
		Running  bool     `json:"running"`
		Images   []string `json:"images"`
		RecentIP []string `json:"recentIp"`
	} `json:"dlna"`
	CacheSize struct {
		Images      int64 `json:"images"`
		Previews    int64 `json:"previews"`
		SearchIndex int64 `json:"searchIndex"`
	} `json:"cacheSize"`
}

var State ObjectState

const migrationStateTopic = "state.change.migration"

var dispatchMigrationWS = func(ctx context.Context, topic string, message map[string]interface{}) {
	go func() {
		if err := common.PublishWS(ctx, topic, message); err != nil {
			slog.DebugContext(ctx, "Could not publish migration state", "error", err)
		}
	}()
}

func LoadState(ctx context.Context) {
	db, _ := models.GetDB(ctx)

	var obj models.KV
	obj, err := gorm.G[models.KV](db).Where("`key` = ?", "state").First(ctx)
	if err == nil {
		if err := json.Unmarshal([]byte(obj.Value), &State); err != nil {
			slog.ErrorContext(ctx, "Failed to load state from database", "error", err)
		}
	}
}

func SaveState(ctx context.Context) {
	data, err := json.Marshal(State)
	if err == nil {
		obj := models.KV{Key: "state", Value: string(data)}
		obj.Save(ctx)
		slog.InfoContext(ctx, "Saved state")
	}
}

func UpdateMigrationStatus(ctx context.Context, current string, progress int, total int, message string) {
	State.Migration.Current = current
	State.Migration.Progress = progress
	State.Migration.Total = total
	State.Migration.Message = message
	State.Migration.IsRunning = true
	publishMigrationState(ctx)
}

func CompleteMigration(ctx context.Context) {
	State.Migration.IsRunning = false
	State.Migration.Current = ""
	State.Migration.Progress = 0
	State.Migration.Total = 0
	State.Migration.Message = ""
	publishMigrationState(ctx)
}

func publishMigrationState(ctx context.Context) {
	dispatchMigrationWS(ctx, migrationStateTopic, map[string]interface{}{
		"is_running": State.Migration.IsRunning,
		"current":    State.Migration.Current,
		"total":      State.Migration.Total,
		"progress":   State.Migration.Progress,
		"message":    State.Migration.Message,
	})
}
