package session

import (
	"context"
	"encoding/json"
	"fmt"
	. "github.com/xbapps/xbvr/pkg/otel"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

var (
	sessionSource      string
	isPlaying          bool
	currentPosition    float64
	currentFileID      int
	currentSceneID     uint
	lastSessionID      uint
	lastSessionSceneID uint
	lastSessionStart   time.Time
	lastSessionEnd     time.Time
)

var currentSessionHeatmap []int

func HasActiveSession(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "session.HasActiveSession")
	defer span.End()
	return lastSessionID != 0
}

// HasActiveSessionState reports whether a watch session is currently open. It
// takes no context and emits no span, so the dead-session cron can poll it
// every tick without producing telemetry for idle periods (idle-guard
// exception, see AGENTS.md).
func HasActiveSessionState() bool {
	return lastSessionID != 0
}

func TrackSessionFromFile(ctx context.Context, f models.File, doNotTrack string) {
	ctx, span := XBVRTrace.Start(ctx, "session.TrackSessionFromFile")
	defer span.End()
	sessionSource = "file"

	if f.SceneID != 0 && doNotTrack != "true" {
		if lastSessionSceneID != f.SceneID {
			newWatchSession(ctx, f.SceneID)
		}

		lastSessionEnd = time.Now()
	}
}

// FinishTrackingFromFile finalizes the session when a file stream ends.
// Currently unused: request contexts are detached from client disconnects
// (server.detachRequestCancelMiddleware), so file sessions are closed by
// CheckForDeadSession after 60s of inactivity instead.
func FinishTrackingFromFile(ctx context.Context, doNotTrack string) {
	ctx, span := XBVRTrace.Start(ctx, "session.FinishTrackingFromFile")
	defer span.End()
	lastSessionEnd = time.Now()
	if doNotTrack != "true" {
		watchSessionFlush(ctx)
	}
}

func TrackSessionFromRemote(ctx context.Context, packet DeoPacket) {
	ctx, span := XBVRTrace.Start(ctx, "session.TrackSessionFromRemote")
	defer span.End()
	if packet.Path == "" || packet.Duration == 0 {
		return
	}

	sessionSource = "deovr"
	isPlaying = packet.PlayerState == PLAYING
	currentPosition = packet.CurrentTime

	tmpPath, err := url.Parse(packet.Path)
	if err != nil {
		return
	}
	tmp := strings.Split(tmpPath.Path, "/")
	tmpCurrentFileID, err := strconv.Atoi(tmp[len(tmp)-1])
	if err != nil {
		return
	}

	// Currently playing file has changed
	if tmpCurrentFileID != currentFileID {
		// Get scene ID
		currentFileID = tmpCurrentFileID

		f := models.File{}
		db, _ := models.GetDB(ctx)
		f, _ = gorm.G[models.File](db).Where("id = ?", currentFileID).First(ctx)

		// Create new session
		if lastSessionSceneID != f.SceneID {
			newWatchSession(ctx, f.SceneID)
		}

		currentSessionHeatmap = make([]int, int(packet.Duration))
	}

	// Keep session alive if Deo is playing
	if packet.PlayerState == PLAYING {
		lastSessionEnd = time.Now()

		position := int(packet.CurrentTime)
		if position > 0 && position < len(currentSessionHeatmap) {
			currentSessionHeatmap[position] = currentSessionHeatmap[position] + 1
		}
	}
}

func CheckForDeadSession(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "session.CheckForDeadSession")
	defer span.End()
	var timeout float64
	if sessionSource == "file" {
		timeout = 60
	} else {
		timeout = 5
	}

	if time.Since(lastSessionEnd).Seconds() > timeout && lastSessionSceneID != 0 && HasActiveSession(ctx) {
		watchSessionFlush(ctx)
		lastSessionID = 0
		lastSessionSceneID = 0
	}
}

func newWatchSession(ctx context.Context, sceneID uint) {
	ctx, span := XBVRTrace.Start(ctx, "session.newWatchSession")
	defer span.End()
	if HasActiveSession(ctx) {
		watchSessionFlush(ctx)
	}

	lastSessionSceneID = sceneID
	lastSessionStart = time.Now()

	obj := models.History{SceneID: sceneID, TimeStart: lastSessionStart}
	obj.Save(ctx)

	var scene models.Scene
	err := scene.GetIfExistByPK(ctx, sceneID)
	if err == nil {
		scene.LastOpened = time.Now()
		scene.Save(ctx)
	} else {
		return
	}

	lastSessionID = obj.ID
	currentSceneID = scene.ID

	slog.InfoContext(ctx, "New session", "session_id", lastSessionID, "scene_id", lastSessionSceneID, "source", sessionSource)
}

func watchSessionFlush(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "session.watchSessionFlush")
	defer span.End()
	var obj models.History
	err := obj.GetIfExist(ctx, lastSessionID)
	if err == nil {
		obj.TimeEnd = lastSessionEnd
		obj.Duration = time.Since(lastSessionStart).Seconds()
		obj.Save(ctx)

		var scene models.Scene
		err := scene.GetIfExistByPK(ctx, lastSessionSceneID)
		if err == nil {
			if !scene.IsWatched {
				scene.IsWatched = true
				scene.Save(ctx)
			}
		}

		slog.InfoContext(ctx, "Session duration", "session_id", lastSessionID, "scene_id", lastSessionSceneID, "duration", time.Since(lastSessionStart).Seconds())

		// Dump heatmap
		// TODO: handle multipart scenes
		if !scene.IsMultipart && sessionSource == "deovr" {
			err = dumpHeatmap(ctx, lastSessionSceneID, currentSessionHeatmap)
			if err != nil {
				slog.ErrorContext(ctx, "Error while writing heatmap data", "error", err)
			}
		}
	}

	currentFileID = 0
	currentSceneID = 0
	lastSessionID = 0
	lastSessionSceneID = 0
}

func dumpHeatmap(ctx context.Context, sceneID uint, data []int) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "session.dumpHeatmap")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	path := path.Join(common.HeatmapDir, fmt.Sprintf("%v.json", sceneID))
	if _, err := os.Stat(path); os.IsNotExist(err) {
		// Create new heatmap
		dataOut, _ := json.Marshal(data)
		os.WriteFile(path, dataOut, 0644)
	} else {
		// Update existing heatmap
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		tmpHeatmap := make([]int, len(data))
		err = json.Unmarshal(b, &tmpHeatmap)
		if err != nil {
			return err
		}

		for k, v := range tmpHeatmap {
			data[k] = data[k] + v
		}

		dataOut, _ := json.Marshal(data)
		os.WriteFile(path, dataOut, 0644)
	}
	return nil
}
