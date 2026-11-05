package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/djherbis/times"
	"github.com/markphelps/optional"
	"github.com/thoas/go-funk"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/ffprobe"
	"github.com/xbapps/xbvr/pkg/models"
	"github.com/xbapps/xbvr/pkg/scrape"
	"go.opentelemetry.io/otel/metric"
	"gorm.io/gorm"
)

var (
	rescanRunsCounter, _ = Meter().Int64Counter("xbvr.tasks.rescan.runs", metric.WithDescription("Number of volume rescans performed"))

	localFilesCountGauge, _           = Meter().Float64Gauge("local_files_count", metric.WithDescription("Number of local files in the library"))
	localFilesSizeGauge, _            = Meter().Float64Gauge("local_files_size", metric.WithDescription("Total size in bytes of local library files"))
	scenesScrapedGauge, _             = Meter().Float64Gauge("scenes_scraped", metric.WithDescription("Number of scenes in the library"))
	scenesDownloadedGauge, _          = Meter().Float64Gauge("scenes_downloaded", metric.WithDescription("Number of downloaded scenes"))
	scenesWatchedOverallGauge, _      = Meter().Float64Gauge("scenes_watched_overall", metric.WithDescription("Number of watched scenes"))
	scenesDownloadedUnwatchedGauge, _ = Meter().Float64Gauge("scenes_downloaded_unwatched", metric.WithDescription("Number of downloaded but unwatched scenes"))
)

// The allowed video extensions are set in the config.go file as they now are user configurable
func getAllowedVideoExt(ctx context.Context) []string {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getAllowedVideoExt")
	defer span.End()
	if len(config.Config.Storage.VideoExt) == 0 {
		return config.DefaultVideoExtensions
	}
	return config.Config.Storage.VideoExt
}

// creationTime returns the file's birth time when available, falling back to
// its modification time. Change time (ctime) is deliberately not used: per
// POSIX it is the inode-change time — it updates on any metadata change
// (chmod/chown/xattr/rename) on macOS and Linux and is always >= mtime, so it
// is not a meaningful proxy for when the file was created.
func creationTime(ctx context.Context, fileTimes times.Timespec) time.Time {
	ctx, span := XBVRTrace.Start(ctx, "tasks.creationTime")
	defer span.End()
	if fileTimes.HasBirthTime() {
		birthTime := fileTimes.BirthTime()
		if hasTimestamp(ctx, birthTime) {
			return birthTime
		}
	}

	return fileTimes.ModTime()
}

func hasTimestamp(ctx context.Context, timestamp time.Time) bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.hasTimestamp")
	defer span.End()
	return !timestamp.IsZero() && !timestamp.Equal(time.Unix(0, 0))
}

func needsCreationTimeRefresh(ctx context.Context, timestamp time.Time) bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.needsCreationTimeRefresh")
	defer span.End()
	return !hasTimestamp(ctx, timestamp)
}

func RescanVolumes(ctx context.Context, id int) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RescanVolumes")
	defer span.End()
	if !models.CheckLock(ctx, "rescan") {
		models.CreateLock(ctx, "rescan")
		defer models.RemoveLock(ctx, "rescan")
		rescanRunsCounter.Add(ctx, 1)

		tlog := slog.With("task", "rescan")
		tlog.InfoContext(ctx, "Start scanning volumes")
		common.RecordRescanMessage("Start scanning volumes")

		models.CheckVolumes(ctx)

		db, _ := models.GetDB(ctx)

		var vol []models.Volume
		if id > 0 {
			vol, _ = gorm.G[models.Volume](db).Where("id=?", id).Find(ctx)
		} else {
			vol, _ = gorm.G[models.Volume](db).Find(ctx)
		}

		var scannedLocalVolumeIDs []uint
		for i := range vol {
			func() {
				ctx, span := XBVRTrace.Start(ctx, "tasks.scanVolume")
				defer span.End()
				tlog.InfoContext(ctx, "Scanning", "path", vol[i].Path)

				switch vol[i].Type {
				case "local":
					scanLocalVolume(ctx, vol[i], db)
					scannedLocalVolumeIDs = append(scannedLocalVolumeIDs, vol[i].ID)
				case "putio":
					scanPutIO(ctx, vol[i], db)
				}
			}()
		}

		if len(scannedLocalVolumeIDs) > 0 {
			var scannedScenes []models.Scene
			db.Model(&models.Scene{}).
				Joins("JOIN files ON files.scene_id = scenes.id").
				Where("files.volume_id IN (?) AND files.scene_id != 0", scannedLocalVolumeIDs).
				Group("scenes.id").
				Find(&scannedScenes)

			for i := range scannedScenes {
				func() {
					ctx, span := XBVRTrace.Start(ctx, "tasks.scannedSceneUpdateStatus")
					defer span.End()
					scannedScenes[i].UpdateStatus(ctx)
				}()
			}
		}

		// Match Scene to File
		var files []models.File

		tlog.InfoContext(ctx, "Matching Scenes to known filenames")
		files, _ = gorm.G[models.File](db).Where("files.scene_id = 0").Find(ctx)

		escape := func(s string) string {
			var buffer bytes.Buffer
			json.HTMLEscape(&buffer, []byte(s))
			return buffer.String()
		}

		// filename variants tried for each unmatched file
		filenameVariants := func(filename string) []string {
			return []string{
				filename,
				strings.Replace(filename, ".funscript", ".mp4", -1),
				strings.Replace(filename, ".hsp", ".mp4", -1),
				strings.Replace(filename, ".srt", ".mp4", -1),
				strings.Replace(filename, ".cmscript", ".mp4", -1),
			}
		}

		// Load all scene filename lists once and match in memory — the
		// previous per-file LIKE '%..%' queries were O(unmatched × scenes)
		// full table scans.
		var sceneRows []struct {
			ID           uint
			FilenamesArr string
		}
		// deleted_at filter: scanning into an anonymous struct bypasses
		// gorm's soft-delete scope, so exclude deleted scenes explicitly —
		// otherwise files bind to deleted scenes (and UpdateStatus on the
		// failed lookup would insert a blank scene row)
		db.Table("scenes").Select("id, filenames_arr").Where("scenes.deleted_at IS NULL").Scan(&sceneRows)
		sceneByFilename := map[string][]uint{}
		for _, row := range sceneRows {
			var names []string
			if err := json.Unmarshal([]byte(row.FilenamesArr), &names); err != nil {
				continue
			}
			for _, name := range names {
				// lowercase keys: the previous LIKE-based matching was
				// case-insensitive for ASCII on sqlite and default MySQL
				// collations
				key := strings.ToLower(escape(name))
				sceneByFilename[key] = append(sceneByFilename[key], row.ID)
			}
		}

		// Same for alternate-source external references when enabled
		var extrefs []models.ExternalReference
		var extrefDataLower []string
		if config.Config.Advanced.UseAltSrcInFileMatching {
			extrefs, _ = gorm.G[models.ExternalReference](db).Preload("XbvrLinks", nil).Where("external_source like 'alternate scene %'").Find(ctx)
			// lowercase once: the previous LIKE-based matching was
			// case-insensitive for ASCII
			extrefDataLower = make([]string, len(extrefs))
			for i, extref := range extrefs {
				extrefDataLower[i] = strings.ToLower(extref.ExternalData)
			}
		}

		for i := range files {
			filename := strings.ToLower(escape(path.Base(files[i].Filename)))
			variants := filenameVariants(filename)

			matchedSceneIDs := map[uint]bool{}
			for _, variant := range variants {
				for _, id := range sceneByFilename[variant] {
					matchedSceneIDs[id] = true
				}
			}

			if len(matchedSceneIDs) == 1 {
				for id := range matchedSceneIDs {
					files[i].SceneID = id
				}
				files[i].Save(ctx)
				var scene models.Scene
				if err := scene.GetIfExistByPK(ctx, files[i].SceneID); err == nil {
					scene.UpdateStatus(ctx)
				}
			} else {
				if len(matchedSceneIDs) == 0 && config.Config.Advanced.UseAltSrcInFileMatching {
					// check if the filename matches in an external_reference record
					var matchedExtRefs []models.ExternalReference
					for i, extref := range extrefs {
						for _, variant := range variants {
							if strings.Contains(extrefDataLower[i], `"`+variant) {
								matchedExtRefs = append(matchedExtRefs, extref)
								break
							}
						}
					}
					if len(matchedExtRefs) == 1 && len(matchedExtRefs[0].XbvrLinks) == 1 {
						// the scene id will be the Internal DB Id from the associated link
						var scene models.Scene
						if err := scene.GetIfExistByPK(ctx, matchedExtRefs[0].XbvrLinks[0].InternalDbId); err != nil {
							// dangling link (e.g. soft-deleted scene) — skip instead
							// of saving a zero-value scene, which inserts a blank row
							continue
						}
						// Add File to the list of Scene filenames
						var pfTxt []string
						if err := json.Unmarshal([]byte(scene.FilenamesArr), &pfTxt); err != nil {
							continue
						}
						pfTxt = append(pfTxt, files[i].Filename)
						if tmp, err := json.Marshal(pfTxt); err == nil {
							scene.FilenamesArr = string(tmp)
						}
						scene.Save(ctx)

						files[i].SceneID = scene.ID
						files[i].Save(ctx)
						scene.UpdateStatus(ctx)
					}
				}
				if files[i].SceneID == 0 && config.Config.Storage.MatchOhash && config.Config.Advanced.StashApiKey != "" {
					hash := files[i].OsHash
					if len(hash) < 16 {
						// the has in xbvr is sometiomes < 16 pad with zeros
						paddingLength := 16 - len(hash)
						hash = strings.Repeat("0", paddingLength) + hash
					}
					queryVariable := scrape.StashVariablesJSON(ctx, map[string]interface{}{
						"fingerprints": map[string]interface{}{
							"value":    hash,
							"modifier": "INCLUDES",
						},
						"page": 1,
					})
					// call Stashdb graphql searching for os_hash
					stashMatches := scrape.GetScenePage(ctx, queryVariable)
					for _, match := range stashMatches.Data.QueryScenes.Scenes {
						if match.ID != "" {
							var externalRefLink models.ExternalReferenceLink
							externalRefLink, _ = gorm.G[models.ExternalReferenceLink](db).Where("external_source = ? AND external_id = ?", "stashdb scene", match.ID).First(ctx)
							if externalRefLink.ID != 0 {
								var scene models.Scene
								if err := scene.GetIfExistByPK(ctx, externalRefLink.InternalDbId); err != nil {
									// dangling link (e.g. soft-deleted scene) — skip
									// instead of binding the file to it and saving a
									// zero-value scene, which inserts a blank row
									continue
								}
								files[i].SceneID = externalRefLink.InternalDbId
								files[i].Save(ctx)

								// add filename tyo the array
								var pfTxt []string
								json.Unmarshal([]byte(scene.FilenamesArr), &pfTxt)
								pfTxt = append(pfTxt, files[i].Filename)
								tmp, _ := json.Marshal(pfTxt)
								scene.FilenamesArr = string(tmp)
								scene.Save(ctx)
								models.AddAction(ctx, scene.SceneID, "match", "filenames_arr", scene.FilenamesArr)

								scene.UpdateStatus(ctx)
								tlog.InfoContext(ctx, "File matched to scene using stashdb hash", "file", path.Base(files[i].Filename), "scene", scene.SceneID, "hash", hash)
							}
						}
					}
				}
			}

			if (i % 50) == 0 {
				tlog.InfoContext(ctx, "Matching Scenes to known filenames", "index", i+1, "total", len(files))
			}
		}

		tlog.InfoContext(ctx, "Generating heatmaps")

		GenerateHeatmaps(ctx)

		tlog.InfoContext(ctx, "Scanning complete")
		common.RecordRescanMessage("Scanning complete")

		// Refresh DB-derived library gauges (also run at startup)
		RefreshLibraryMetrics(ctx)
	}
}

// RefreshLibraryMetrics records the DB-derived library gauges (file counts,
// sizes, scene totals). It is called at startup so the values are present
// before any user-triggered rescan, and again after each rescan.
func RefreshLibraryMetrics(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RefreshLibraryMetrics")
	defer span.End()

	db, _ := models.GetDB(ctx)

	var localFilesCount int64
	var localFilesSize int64
	// single pass: count and sum sizes in SQL instead of scanning all rows
	db.Model(models.File{}).
		Joins("left join volumes on files.volume_id = volumes.id").
		Where("volumes.type = ?", "local").
		Select("count(*) as cnt, coalesce(sum(files.size), 0) as size").
		Row().Scan(&localFilesCount, &localFilesSize)
	localFilesCountGauge.Record(ctx, float64(localFilesCount))
	localFilesSizeGauge.Record(ctx, float64(localFilesSize))

	r := models.RequestSceneList{}
	scenesScrapedGauge.Record(ctx, float64(models.QueryScenes(ctx, r, false).Results))

	r = models.RequestSceneList{IsAvailable: optional.NewBool(true)}
	scenesDownloadedGauge.Record(ctx, float64(models.QueryScenes(ctx, r, false).Results))

	r = models.RequestSceneList{IsWatched: optional.NewBool(true)}
	scenesWatchedOverallGauge.Record(ctx, float64(models.QueryScenes(ctx, r, false).Results))

	r = models.RequestSceneList{IsWatched: optional.NewBool(false), IsAvailable: optional.NewBool(true)}
	scenesDownloadedUnwatchedGauge.Record(ctx, float64(models.QueryScenes(ctx, r, false).Results))

	if byDevice, err := models.TranscodeCacheByDevice(ctx); err != nil {
		slog.ErrorContext(ctx, "Failed to load transcode file metrics", "error", err)
	} else {
		refreshTranscodeGauges(ctx, byDevice)
	}
}

func scanLocalVolume(ctx context.Context, vol models.Volume, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.scanLocalVolume")
	defer span.End()
	tlog := slog.With("task", "rescan")
	allowedVideoExt := getAllowedVideoExt(ctx)
	if vol.IsMounted(ctx) {

		var videoProcList []string
		var scriptProcList []string
		var hspProcList []string
		var subtitlesProcList []string
		_ = filepath.Walk(vol.Path, func(path string, f os.FileInfo, err error) error {
			if err != nil {
				return nil
			}
			if !f.Mode().IsDir() {
				// Make sure the filename should be considered
				if !strings.HasPrefix(filepath.Base(path), ".") && funk.Contains(allowedVideoExt, strings.ToLower(filepath.Ext(path))) {
					var fl models.File
					fl, err = gorm.G[models.File](db).Where("path = ? AND filename = ?", filepath.Dir(path), filepath.Base(path)).First(ctx)

					if errors.Is(err, gorm.ErrRecordNotFound) || fl.VolumeID == 0 || fl.VideoDuration == 0 || fl.VideoProjection == "" || fl.Size != f.Size() || fl.OsHash == "" || needsCreationTimeRefresh(ctx, fl.CreatedTime) || fl.VideoProfile == "" || fl.VideoPixFmt == "" || fl.TranscodeStatus == 0 {
						videoProcList = append(videoProcList, path)
					}
				}

				if !strings.HasPrefix(filepath.Base(path), ".") && (filepath.Ext(path) == ".funscript" || strings.ToLower(filepath.Ext(path)) == ".cmscript") {
					scriptProcList = append(scriptProcList, path)
				}
				if !strings.HasPrefix(filepath.Base(path), ".") && filepath.Ext(path) == ".hsp" {
					hspProcList = append(hspProcList, path)
				}
				if !strings.HasPrefix(filepath.Base(path), ".") && (filepath.Ext(path) == ".srt" || filepath.Ext(path) == ".ssa" || filepath.Ext(path) == ".ass") {
					subtitlesProcList = append(subtitlesProcList, path)
				}
			}
			return nil
		})

		filenameSeparator := regexp.MustCompile("[ _.-]+")

		for j, path := range videoProcList {
			func() {
				ctx, span := XBVRTrace.Start(ctx, "tasks.scanVideoFile")
				defer span.End()
				fStat, err := os.Stat(path)
				if err != nil {
					tlog.ErrorContext(ctx, "Can't stat file", "path", path, "error", err)
					return
				}
				fTimes, err := times.Stat(path)
				if err != nil {
					tlog.ErrorContext(ctx, "Can't get the modification/creation times for file", "path", path, "error", err)
					return
				}

				var fl models.File
				fl = models.File{Path: filepath.Dir(path), Filename: filepath.Base(path), Type: "video"}
				if got, err := gorm.G[models.File](db).Where("path = ? AND filename = ? AND type = ?", fl.Path, fl.Filename, fl.Type).First(ctx); err == nil {
					fl = got
				} else if errors.Is(err, gorm.ErrRecordNotFound) {
					_ = gorm.G[models.File](db).Create(ctx, &fl)
				}

				fl.Size = fStat.Size()
				fl.CreatedTime = creationTime(ctx, fTimes)
				fl.UpdatedTime = fTimes.ModTime()
				fl.VolumeID = vol.ID

				hash, err := Hash(ctx, path)
				if err == nil {
					fl.OsHash = fmt.Sprintf("%x", hash)
				}

				ffdata, err := ffprobe.GetProbeData(ctx, path, time.Second*5)
				if err != nil {
					tlog.ErrorContext(ctx, "Error running ffprobe", "path", path, "error", err)
				} else {
					vs := ffdata.GetFirstVideoStream()
					if vs == nil {
						tlog.ErrorContext(ctx, "No video stream in file", "path", path)
					} else {
						if vs.BitRate != "" {
							bitRate, _ := strconv.Atoi(vs.BitRate)
							fl.VideoBitRate = bitRate
						}
						fl.VideoAvgFrameRate = vs.AvgFrameRate
						fl.VideoCodecName = vs.CodecName
						fl.VideoProfile = vs.Profile
						fl.VideoLevel = vs.Level
						fl.VideoBitDepth = vs.BitDepth()
						fl.VideoPixFmt = vs.PixFmt
						fl.VideoColorTransfer = vs.ColorTransfer
						fl.VideoWidth = vs.Width
						fl.VideoHeight = vs.Height
						if dur, err := strconv.ParseFloat(vs.Duration, 64); err == nil {
							fl.VideoDuration = dur
						} else if ffdata.Format.DurationSeconds > 0.0 {
							fl.VideoDuration = ffdata.Format.DurationSeconds
						}
						fl.HasAlpha = false

						if vs.Height*2 == vs.Width || vs.Width > vs.Height {
							fl.VideoProjection = "180_sbs"
							nameparts := filenameSeparator.Split(strings.ToLower(filepath.Base(path)), -1)
							for i, part := range nameparts {
								if part == "mkx200" || part == "mkx220" || part == "rf52" || part == "fisheye190" || part == "vrca220" || part == "flat" {
									fl.VideoProjection = part
									break
								} else if part == "fisheye" || part == "f180" || part == "180f" {
									fl.VideoProjection = "fisheye"
									break
								} else if i < len(nameparts)-1 && (part+"_"+nameparts[i+1] == "mono_360" || part+"_"+nameparts[i+1] == "mono_180") {
									fl.VideoProjection = nameparts[i+1] + "_mono"
									break
								} else if i < len(nameparts)-1 && (part+"_"+nameparts[i+1] == "360_mono" || part+"_"+nameparts[i+1] == "180_mono") {
									fl.VideoProjection = part + "_mono"
									break
								}
							}
							if fl.VideoProjection == "mkx200" || fl.VideoProjection == "mkx220" || fl.VideoProjection == "rf52" || fl.VideoProjection == "fisheye190" || fl.VideoProjection == "vrca220" {
								// alpha passthrough only works with fisheye projections
								for _, part := range nameparts {
									if part == "alpha" {
										fl.HasAlpha = true
										break
									}
								}
							}
						}

						if vs.Height == vs.Width {
							fl.VideoProjection = "360_tb"
						}

						fl.CalculateFramerate(ctx)

						// Quest-target candidate classification (all probe
						// fields incl. fps are populated by this point). Colors
						// are static per device family — the quality tier does
						// not change them.
						fam := models.TranscodeFamilyForDevice(config.Config.Library.Transcoding.TargetDevice)
						fl.TranscodeStatus = int(models.ClassifyFile(fl, fam))
					}
				}

				err = fl.Save(ctx)
				if err != nil {
					tlog.ErrorContext(ctx, "New file, but got error", "path", path, "error", err)
				}

				tlog.InfoContext(ctx, "Scanning", "path", vol.Path, "index", j+1, "total", len(videoProcList))
			}()
		}

		for _, path := range scriptProcList {
			var fl models.File
			fl = models.File{Path: filepath.Dir(path), Filename: filepath.Base(path), Type: "script"}
			if got, err := gorm.G[models.File](db).Where("path = ? AND filename = ? AND type = ?", fl.Path, fl.Filename, fl.Type).First(ctx); err == nil {
				fl = got
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				_ = gorm.G[models.File](db).Create(ctx, &fl)
			}

			fStat, err := os.Stat(path)
			if err != nil {
				tlog.ErrorContext(ctx, "Can't stat file", "path", path, "error", err)
				continue
			}
			fTimes, err := times.Stat(path)
			if err != nil {
				tlog.ErrorContext(ctx, "Can't get the modification/creation times for file", "path", path, "error", err)
				continue
			}

			if fStat.Size() != fl.Size {
				fl.Size = fStat.Size()
				fl.HasHeatmap = false
				fl.VideoDuration = 0.0
			}

			if fl.VideoDuration < 0.01 {
				duration, err := getFunscriptDuration(ctx, path)
				if err == nil {
					fl.VideoDuration = duration
				}
			}

			fl.CreatedTime = creationTime(ctx, fTimes)
			fl.UpdatedTime = fTimes.ModTime()
			fl.VolumeID = vol.ID
			fl.Save(ctx)
		}

		for _, path := range hspProcList {
			ScanLocalHspFile(ctx, path, vol.ID, 0)
		}

		for _, path := range subtitlesProcList {
			ScanLocalSubtitlesFile(ctx, path, vol.ID, 0)
		}

		vol.LastScan = time.Now()
		vol.Save(ctx)

		var scene models.Scene
		// Check if files are still present at the location
		allFiles := vol.Files(ctx)
		for i := range allFiles {
			if !allFiles[i].Exists(ctx) {
				slog.InfoContext(ctx, "file", "path", allFiles[i].GetPath(ctx))
				gorm.G[models.File](db).Where("id = ?", allFiles[i].ID).Delete(ctx)
				if allFiles[i].SceneID != 0 {
					scene.GetIfExistByPK(ctx, allFiles[i].SceneID)
					scene.UpdateStatus(ctx)
				}
			}
		}
	}
}

func scanPutIO(ctx context.Context, vol models.Volume, db *gorm.DB) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.scanPutIO")
	defer span.End()
	allowedVideoExt := getAllowedVideoExt(ctx)
	client := vol.GetPutIOClient(ctx)

	acct, err := client.Account.Info(ctx)
	if err != nil {
		vol.IsAvailable = false
		vol.Save(ctx)
		return
	}

	files, _, err := client.Files.List(ctx, -1)
	if err != nil {
		return
	}

	// Walk
	var currentFileID []string
	for i := range files {
		if !files[i].IsDir() && funk.Contains(allowedVideoExt, strings.ToLower(filepath.Ext(files[i].Name))) {
			var fl models.File
			fl, err = gorm.G[models.File](db).Where("path = ? AND filename = ?", strconv.FormatInt(files[i].ID, 10), files[i].Name).First(ctx)

			if errors.Is(err, gorm.ErrRecordNotFound) {
				fl = models.File{Path: strconv.FormatInt(files[i].ID, 10), Filename: files[i].Name}
				_ = gorm.G[models.File](db).Create(ctx, &fl)
				fl.VideoProjection = "180_sbs"
				fl.Size = files[i].Size
				fl.Type = "video"
				fl.CreatedTime = files[i].CreatedAt.Time
				fl.UpdatedTime = files[i].UpdatedAt.Time
				fl.VolumeID = vol.ID
				fl.OsHash = files[i].OpensubtitlesHash
				fl.Save(ctx)
			}

			currentFileID = append(currentFileID, strconv.FormatInt(files[i].ID, 10))
		}
	}

	var scene models.Scene
	// Check if local files are present in listing
	allFiles := vol.Files(ctx)
	for i := range allFiles {
		if !funk.ContainsString(currentFileID, allFiles[i].Path) {
			slog.InfoContext(ctx, "file", "path", allFiles[i].GetPath(ctx))
			gorm.G[models.File](db).Where("id = ?", allFiles[i].ID).Delete(ctx)
			if allFiles[i].SceneID != 0 {
				scene.GetIfExistByPK(ctx, allFiles[i].SceneID)
				scene.UpdateStatus(ctx)
			}
		}
	}

	// Update volume info
	vol.IsAvailable = true
	vol.Path = "Put.io (" + acct.Username + ")"
	vol.LastScan = time.Now()
	vol.Save(ctx)
}
func RefreshSceneStatuses(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.RefreshSceneStatuses")
	defer span.End()
	// refreshes the status of all scenes
	tlog := slog.With("task", "rescan")
	tlog.InfoContext(ctx, "Update status of Scenes")
	db, _ := models.GetDB(ctx)

	// iterate IDs and load each scene individually instead of materializing
	// the entire scenes table at once
	var ids []uint
	db.Model(&models.Scene{}).Pluck("id", &ids)

	for i, id := range ids {
		if got, err := gorm.G[models.Scene](db).Where("id = ?", id).First(ctx); err == nil {
			got.UpdateStatus(ctx)
		}
		if (i % 70) == 0 {
			tlog.InfoContext(ctx, "Update status of Scenes", "index", i+1, "total", len(ids))
		}
	}

	tlog.InfoContext(ctx, "Scene status refresh complete")
}
func ScanLocalHspFile(ctx context.Context, path string, volID uint, sceneId uint) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScanLocalHspFile")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var fl models.File
	fl = models.File{Path: filepath.Dir(path), Filename: filepath.Base(path), Type: "hsp"}
	if got, err := gorm.G[models.File](db).Where("path = ? AND filename = ? AND type = ?", fl.Path, fl.Filename, fl.Type).First(ctx); err == nil {
		fl = got
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		_ = gorm.G[models.File](db).Create(ctx, &fl)
	}

	fStat, err := os.Stat(path)
	if err != nil {
		slog.ErrorContext(ctx, "Can't stat file", "path", path, "error", err)
		return
	}
	fTimes, err := times.Stat(path)
	if err != nil {
		slog.ErrorContext(ctx, "Can't get the modification/creation times for file", "path", path, "error", err)
		return
	}

	fl.Size = fStat.Size()
	fl.CreatedTime = creationTime(ctx, fTimes)
	fl.UpdatedTime = fTimes.ModTime()
	fl.VolumeID = volID
	if sceneId > 0 {
		fl.SceneID = sceneId
	}
	fl.Save(ctx)

}

func ScanLocalSubtitlesFile(ctx context.Context, path string, volID uint, sceneId uint) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ScanLocalSubtitlesFile")
	defer span.End()
	db, _ := models.GetDB(ctx)

	var fl models.File
	fl = models.File{Path: filepath.Dir(path), Filename: filepath.Base(path), Type: "subtitles"}
	if got, err := gorm.G[models.File](db).Where("path = ? AND filename = ? AND type = ?", fl.Path, fl.Filename, fl.Type).First(ctx); err == nil {
		fl = got
	} else if errors.Is(err, gorm.ErrRecordNotFound) {
		_ = gorm.G[models.File](db).Create(ctx, &fl)
	}

	fStat, err := os.Stat(path)
	if err != nil {
		slog.ErrorContext(ctx, "Can't stat file", "path", path, "error", err)
		return
	}
	fTimes, err := times.Stat(path)
	if err != nil {
		slog.ErrorContext(ctx, "Can't get the modification/creation times for file", "path", path, "error", err)
		return
	}

	fl.Size = fStat.Size()
	fl.CreatedTime = creationTime(ctx, fTimes)
	fl.UpdatedTime = fTimes.ModTime()
	fl.VolumeID = volID
	if sceneId > 0 {
		fl.SceneID = sceneId
	}
	fl.Save(ctx)
}
