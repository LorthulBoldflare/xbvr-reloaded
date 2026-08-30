package common

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
)

// logLevel is the mutable level gate shared by the writer and WAMP sides of
// the fanout handler. It is reconfigured by InitLogging.
var logLevel = new(slog.LevelVar)

// logWriter holds the terminal/file writer handler. It starts as a discard
// handler (pre-InitLogging records go to slog's stock default on stderr) and
// is swapped for the real file+stdout handler by InitLogging.
var logWriter = newWriterSlot()

func newWriterSlot() *atomic.Value {
	p := &atomic.Value{}
	p.Store(slog.Handler(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: logLevel})))
	return p
}

// fanoutHandler fans every record out to the terminal/file writer and to the
// WAMP `service.log` topic (replacing the former logrus WampHook). It is the
// single slog handler installed via slog.SetDefault in InitLogging.
type fanoutHandler struct {
	attrs []slog.Attr
}

func (h *fanoutHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= logLevel.Level()
}

func (h *fanoutHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr{}, h.attrs...), attrs...)
	return &c
}

func (h *fanoutHandler) WithGroup(name string) slog.Handler {
	return h
}

func (h *fanoutHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < logLevel.Level() {
		return nil
	}

	// Terminal/file side: hand the record (including With-derived attrs) to
	// the current writer handler.
	rec := r.Clone()
	rec.AddAttrs(h.attrs...)
	if w, ok := logWriter.Load().(slog.Handler); ok {
		_ = w.Handle(ctx, rec)
	}

	// WAMP side: publish the same payload shape the old logrus WampHook
	// produced — both UIs route on the lowercase `level` and `data.task`.
	data := make(map[string]interface{}, r.NumAttrs()+len(h.attrs))
	for _, a := range h.attrs {
		data[a.Key] = a.Value.Any()
	}
	r.Attrs(func(a slog.Attr) bool {
		data[a.Key] = a.Value.Any()
		return true
	})
	publisher, err := GetWampClient(ctx)
	if err != nil {
		return err
	}
	err = publisher.Publish("service.log", nil, nil, map[string]interface{}{
		"level":     strings.ToLower(r.Level.String()),
		"message":   r.Message,
		"data":      data,
		"timestamp": r.Time.String(),
	})
	if err != nil {
		// drop the shared connection so the next log line reconnects
		ResetWampClient(ctx)
		return err
	}
	return nil
}

func InitLogging(ctx context.Context) {
	logLevel.Set(slog.LevelInfo)
	if EnvConfig.Debug {
		logLevel.Set(slog.LevelDebug)
	}

	// create / open log file in AppDir folder
	lfile, err := os.OpenFile(AppDir+"/xbvr.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err == nil {
		logWriter.Store(slog.NewTextHandler(io.MultiWriter(lfile, os.Stdout), &slog.HandlerOptions{Level: logLevel}))
	} else {
		slog.WarnContext(ctx, "Failed to log to file, using default stderr", "error", err)
		logWriter.Store(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))
	}

	slog.SetDefault(slog.New(&fanoutHandler{}))
}
