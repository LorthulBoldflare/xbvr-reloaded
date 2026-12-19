package server

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/robfig/cron/v3"
	"github.com/xbapps/xbvr/pkg/api"
	"github.com/xbapps/xbvr/pkg/backup"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/session"
	"github.com/xbapps/xbvr/pkg/tasks"
	"go.opentelemetry.io/otel/trace"
)

var cronInstance *cron.Cron
var rescrapTask cron.EntryID
var rescanTask cron.EntryID
var previewTask cron.EntryID
var actorScrapeTask cron.EntryID
var stashdbScrapeTask cron.EntryID
var linkScenesTask cron.EntryID
var transcodeTask cron.EntryID

func SetupCron(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "server.SetupCron")
	defer span.End()
	// cron's default logger writes to stdout; bridge it into slog.
	cronInstance = cron.New(cron.WithLogger(common.CronLogBridge{}))
	if _, err := cronInstance.AddFunc("@every 2s", func() {
		if !session.HasActiveSessionState() {
			// No open watch session: the dead-session check is a guaranteed
			// no-op, so skip the tick without emitting a span — an idle server
			// would otherwise export an empty trace every 2s (idle-guard
			// exception, see AGENTS.md).
			return
		}
		ctx, span := newCronSpan(ctx, "server.deadSessionCheckCron")
		defer span.End()
		session.CheckForDeadSession(ctx)
	}); err != nil {
		slog.WarnContext(ctx, "Failed to setup dead-session check task", "error", err)
	}
	if _, err := cronInstance.AddFunc("@every 6h", func() {
		ctx, span := newCronSpan(ctx, "server.calculateCacheSizesCron")
		defer span.End()
		tasks.CalculateCacheSizes(ctx)
	}); err != nil {
		slog.WarnContext(ctx, "Failed to setup cache-size task", "error", err)
	}
	if _, err := cronInstance.AddFunc("@every 1h", func() {
		ctx, span := newCronSpan(ctx, "server.backupCleanupCron")
		defer span.End()
		if _, err := backup.Cleanup(ctx, config.Config.Advanced.BackupRetentionDays); err != nil {
			slog.WarnContext(ctx, "Failed to clean up old database backups", "error", err)
		}
	}); err != nil {
		slog.WarnContext(ctx, "Failed to setup backup cleanup task", "error", err)
	}
	addCron := func(name string, schedule config.CronSchedule, fn func()) cron.EntryID {
		spec := formatCronSchedule(ctx, schedule)
		slog.InfoContext(ctx, "Setup task", "task", name, "spec", spec)
		id, err := cronInstance.AddFunc(spec, fn)
		if err != nil {
			// previously discarded: an invalid schedule (e.g. "@every 0h")
			// silently disabled the task
			slog.WarnContext(ctx, "Failed to setup task with schedule", "task", name, "spec", spec, "error", err)
		}
		return id
	}
	if config.Config.Cron.RescrapeSchedule.Enabled {
		rescrapTask = addCron("Rescrape", config.CronSchedule(config.Config.Cron.RescrapeSchedule), func() { scrapeCron(ctx) })
	}
	if config.Config.Cron.RescanSchedule.Enabled {
		rescanTask = addCron("Rescan", config.CronSchedule(config.Config.Cron.RescanSchedule), func() { rescanCron(ctx) })
	}
	if config.Config.Cron.PreviewSchedule.Enabled {
		previewTask = addCron("Preview Generation", config.CronSchedule(config.Config.Cron.PreviewSchedule), func() { generatePreviewCron(ctx) })
	}
	if config.Config.Cron.ActorRescrapeSchedule.Enabled {
		actorScrapeTask = addCron("Actor Rescrape", config.CronSchedule(config.Config.Cron.ActorRescrapeSchedule), func() { actorRescrapeCron(ctx) })
	}
	if config.Config.Cron.StashdbRescrapeSchedule.Enabled {
		stashdbScrapeTask = addCron("Stashdb Rescrape", config.CronSchedule(config.Config.Cron.StashdbRescrapeSchedule), func() { stashdbRescrapeCron(ctx) })
	}
	if config.Config.Cron.LinkScenesSchedule.Enabled {
		linkScenesTask = addCron("Link Scenes", config.CronSchedule(config.Config.Cron.LinkScenesSchedule), func() { linkScenesCron(ctx) })
	}
	if config.Config.Cron.TranscodeSchedule.Enabled {
		transcodeTask = addCron("Transcoding", config.CronSchedule(config.Config.Cron.TranscodeSchedule), func() { transcodeCron(ctx) })
	}
	cronInstance.Start()

	go func() {
		ctx, span := DetachedSpan(ctx, "server.initialCacheSizes")
		defer span.End()
		tasks.CalculateCacheSizes(ctx)
	}()
	go func() {
		ctx, span := DetachedSpan(ctx, "server.initialLibraryMetrics")
		defer span.End()
		tasks.RefreshLibraryMetrics(ctx)
	}()

	if config.Config.Cron.RescrapeSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.RescrapeSchedule.RunAtStartDelay)*time.Minute, func() { scrapeCron(ctx) })
	}
	if config.Config.Cron.RescanSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.RescanSchedule.RunAtStartDelay)*time.Minute, func() { rescanCron(ctx) })
	}
	if config.Config.Cron.PreviewSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.PreviewSchedule.RunAtStartDelay)*time.Minute, func() { generatePreviewCron(ctx) })
	}
	if config.Config.Cron.ActorRescrapeSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.ActorRescrapeSchedule.RunAtStartDelay)*time.Minute, func() { actorRescrapeCron(ctx) })
	}
	if config.Config.Cron.StashdbRescrapeSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.StashdbRescrapeSchedule.RunAtStartDelay)*time.Minute, func() { stashdbRescrapeCron(ctx) })
	}
	if config.Config.Cron.LinkScenesSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.LinkScenesSchedule.RunAtStartDelay)*time.Minute, func() { linkScenesCron(ctx) })
	}
	if config.Config.Cron.TranscodeSchedule.RunAtStartDelay > 0 {
		time.AfterFunc(time.Duration(config.Config.Cron.TranscodeSchedule.RunAtStartDelay)*time.Minute, func() { transcodeCron(ctx) })
	}

	slog.InfoContext(ctx, "Next Rescrape Task at "+fmt.Sprint(cronInstance.Entry(rescrapTask).Next))
	slog.InfoContext(ctx, "Next Rescan Task at "+fmt.Sprint(cronInstance.Entry(rescanTask).Next))
	slog.InfoContext(ctx, "Next Preview Generation Task at "+fmt.Sprint(cronInstance.Entry(previewTask).Next))
	slog.InfoContext(ctx, "Next Actor Rescripe Task at "+fmt.Sprint(cronInstance.Entry(actorScrapeTask).Next))
	slog.InfoContext(ctx, "Next Stashdb Rescrape Task at "+fmt.Sprint(cronInstance.Entry(stashdbScrapeTask).Next))
	slog.InfoContext(ctx, "Next Link Scenes Task at "+fmt.Sprint(cronInstance.Entry(linkScenesTask).Next))
	slog.InfoContext(ctx, "Next Transcoding Task at "+fmt.Sprint(cronInstance.Entry(transcodeTask).Next))
}

// newCronSpan starts the trace for one cron job execution. The cron schedule
// is the trace boundary: each execution is its own trace rooted at the cron
// job span (e.g. server.rescanCron), and everything the execution does —
// loops and goroutine fan-out included — nests under that root via the
// returned ctx (plain XBVRTrace.Start; see tasks.runScrapers).
func newCronSpan(ctx context.Context, name string) (context.Context, trace.Span) {
	return XBVRTrace.Start(ctx, name, trace.WithNewRoot())
}

func scrapeCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.scrapeCron")
	defer span.End()
	if !session.HasActiveSession(ctx) {
		tasks.Scrape(ctx, "_enabled", "", "")
	}
	slog.InfoContext(ctx, "Next Rescrape Task at "+fmt.Sprint(cronInstance.Entry(rescrapTask).Next))
}

func rescanCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.rescanCron")
	defer span.End()
	if !session.HasActiveSession(ctx) {
		tasks.RescanVolumes(ctx, -1)
	}
	slog.InfoContext(ctx, "Next Rescan Task at "+fmt.Sprint(cronInstance.Entry(rescanTask).Next))
}
func actorRescrapeCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.actorRescrapeCron")
	defer span.End()
	if !session.HasActiveSession(ctx) {
		tasks.ScrapeActors(ctx)
	}
	slog.InfoContext(ctx, "Next Actor Rescrape Task at "+fmt.Sprint(cronInstance.Entry(actorScrapeTask).Next))
}
func stashdbRescrapeCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.stashdbRescrapeCron")
	defer span.End()
	if !session.HasActiveSession(ctx) {
		api.StashdbRunAll(ctx)
	}
	slog.InfoContext(ctx, "Next Stashdb Rescrape Task at "+fmt.Sprint(cronInstance.Entry(stashdbScrapeTask).Next))
}

func linkScenesCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.linkScenesCron")
	defer span.End()
	if !session.HasActiveSession(ctx) {
		tasks.MatchAlternateSources(ctx)
	}
	slog.InfoContext(ctx, "Next Link Scenes Task at "+fmt.Sprint(cronInstance.Entry(rescrapTask).Next))
}

var previewGenerateInProgress = false

func generatePreviewCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.generatePreviewCron")
	defer span.End()
	if !session.HasActiveSession(ctx) || !previewGenerateInProgress {
		previewGenerateInProgress = true
		defer func() {
			previewGenerateInProgress = false
		}()

		tasks.GeneratePreviews(ctx)
	}
	slog.InfoContext(ctx, "Next Preview Generation Task at "+fmt.Sprint(cronInstance.Entry(previewTask).Next))
}

var transcodeInProgress = false

func transcodeCron(ctx context.Context) {
	ctx, span := newCronSpan(ctx, "server.transcodeCron")
	defer span.End()
	if !session.HasActiveSession(ctx) || !transcodeInProgress {
		transcodeInProgress = true
		defer func() {
			transcodeInProgress = false
		}()

		if !config.Config.Cron.TranscodeSchedule.UseRange {
			tasks.GenerateTranscodes(ctx, nil)
		} else {
			endTime := calcEndTime(ctx, config.Config.Cron.TranscodeSchedule.HourStart, config.Config.Cron.TranscodeSchedule.HourEnd, config.Config.Cron.TranscodeSchedule.MinuteStart)
			slog.InfoContext(ctx, "Transcoding will stop at "+fmt.Sprint(endTime))
			tasks.GenerateTranscodes(ctx, &endTime)
		}
	}
	slog.InfoContext(ctx, "Next Transcoding Task at "+fmt.Sprint(cronInstance.Entry(transcodeTask).Next))
}
func formatCronSchedule(ctx context.Context, schedule config.CronSchedule) string {
	ctx,
		// 	this routine will format a crontab range description, https://crontab.guru is a good tool to decode the range description generated
		// 	if the start hour > end hour then the time range will extend across midnight into the next day
		//		to achieve this with cron you create a range from the start until midnight and then a second from from midnight to the end time
		//		we need to calculate the start time for the range after midnight to make sure we still get the right iterval
		span := XBVRTrace.Start(ctx, "server.formatCronSchedule")
	defer span.End()

	hourInterval := ""
	formattedHourSchedule := ""

	if !schedule.UseRange {
		return fmt.Sprintf("@every %vh", schedule.HourInterval)
	}

	if schedule.HourInterval > 0 {
		hourInterval = fmt.Sprintf("/%v", schedule.HourInterval)
	}
	if schedule.HourStart > schedule.HourEnd { // if the start > end, time range goes over midnight into the next day
		afterMidnightStart := (schedule.HourInterval - ((24 - schedule.HourStart) % schedule.HourInterval)) % schedule.HourInterval // calculate what time after midnight to restart
		if afterMidnightStart <= schedule.HourEnd {
			// schedule the range needed to start after midnight
			formattedHourSchedule = fmt.Sprintf("%v-%v%v,%v-23%v", afterMidnightStart, schedule.HourEnd, hourInterval, schedule.HourStart, hourInterval)
		} else {
			// the interval was too big to schedule after midnight before reaching the end time, so only create the pre midnight range
			formattedHourSchedule = fmt.Sprintf("%v-23%v", schedule.HourStart, hourInterval)
		}
	} else {
		formattedHourSchedule = fmt.Sprintf("%v-%v%v", schedule.HourStart, schedule.HourEnd, hourInterval)
	}
	return fmt.Sprintf("%v %v * * *", schedule.MinuteStart, formattedHourSchedule)
}
func calcEndTime(ctx context.Context, startHour int, endHour int, minuteStart int) time.Time {
	ctx, span := XBVRTrace.Start(ctx, "server.calcEndTime")
	defer span.End()

	dt := time.Now()
	if startHour > endHour {
		if dt.Hour() > endHour {
			return time.Date(dt.Year(), dt.Month(), dt.Day(), 23, 59, 0, 0, dt.Location())
		} else {
			return time.Date(dt.Year(), dt.Month(), dt.Day(), endHour, minuteStart, 0, 0, dt.Location())
		}
	} else {
		return time.Date(dt.Year(), dt.Month(), dt.Day(), endHour, minuteStart, 0, 0, dt.Location())
	}
}
