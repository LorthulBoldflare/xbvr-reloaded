package common

import (
	"context"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
)

// SkipWampAttr is the slog attribute key that, when set to true on a record,
// keeps the fanout handler from republishing that record to the WAMP
// "service.log" topic. It marks log output that must not re-enter the WAMP
// transport (the WAMP client library itself) and high-volume traces (SQL).
// The marker is internal only: the fanout strips it from every output leg.
const SkipWampAttr = "skipwamp"

// logLevel is the mutable level gate shared by the writer, OTel and WAMP
// sides of the fanout handler. It is reconfigured by InitLogging.
var logLevel = new(slog.LevelVar)

// logWriter holds the log-file writer handler. It starts as a discard
// handler (pre-InitLogging records go to the slog default installed by
// pkg/otel) and is swapped for the real file handler by InitLogging.
// Console output is deliberately not written here: stdout is owned by the
// OTel stdoutlog pipeline below slog (slog -> OTel -> stdout).
var logWriter = newWriterSlot()

func newWriterSlot() *atomic.Value {
	p := &atomic.Value{}
	p.Store(slog.Handler(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: logLevel})))
	return p
}

// otelErrorLogger writes only to the log-file writer leg. It backs the OTel
// SDK error handler, whose records must never re-enter the OTel pipeline
// (an exporter failure reported back into the exporter would recurse).
var otelErrorLogger = slog.New(writerSlotHandler{})

func isSkipWampAttr(a slog.Attr) bool {
	return a.Key == SkipWampAttr && a.Value.Kind() == slog.KindBool && a.Value.Bool()
}

// fanoutHandler fans every record out to the log-file writer, to the
// OpenTelemetry log pipeline (whose stdoutlog exporter owns console output),
// and to the WAMP `service.log` topic (replacing the former logrus
// WampHook). It is the single slog handler installed via slog.SetDefault in
// InitLogging; everything that logs must flow through it.
type fanoutHandler struct {
	attrs []slog.Attr
	otel  slog.Handler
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

	// Merge the record with the With-derived attrs, hoisting the internal
	// skipwamp marker out and stripping it from all output legs.
	skipWamp := false
	for _, a := range h.attrs {
		if isSkipWampAttr(a) {
			skipWamp = true
			break
		}
	}
	rec := slog.NewRecord(r.Time, r.Level, r.Message, r.PC)
	r.Attrs(func(a slog.Attr) bool {
		if isSkipWampAttr(a) {
			skipWamp = true
		} else {
			rec.AddAttrs(a)
		}
		return true
	})
	for _, a := range h.attrs {
		if !isSkipWampAttr(a) {
			rec.AddAttrs(a)
		}
	}

	// Log-file side.
	if w, ok := logWriter.Load().(slog.Handler); ok {
		_ = w.Handle(ctx, rec)
	}

	// OTel side: slog -> OTel -> stdoutlog exporter -> stdout.
	if h.otel != nil {
		_ = h.otel.Handle(ctx, rec)
	}

	if skipWamp {
		return nil
	}

	// WAMP side: publish the same payload shape the old logrus WampHook
	// produced — both UIs route on the lowercase `level` and `data.task`.
	data := make(map[string]interface{}, rec.NumAttrs())
	rec.Attrs(func(a slog.Attr) bool {
		data[a.Key] = a.Value.Any()
		return true
	})
	publisher, err := GetWampClient(ctx)
	if err != nil {
		return nil
	}
	if err := publisher.Publish("service.log", nil, nil, map[string]interface{}{
		"level":     strings.ToLower(r.Level.String()),
		"message":   r.Message,
		"data":      data,
		"timestamp": r.Time.String(),
	}); err != nil {
		// drop the shared connection so the next log line reconnects
		ResetWampClient(ctx)
	}
	// slog discards handler errors (Logger.log ignores the Handle return), so
	// WAMP publish failures are deliberately swallowed after the reconnect
	// reset — a down WAMP server must not break application logging.
	return nil
}

// writerSlotHandler resolves the logWriter slot at Handle time. Diagnostics
// that must bypass the fanout (OTel SDK self-diagnostics) log through this
// handler so they land in the log file without re-entering the OTel leg.
type writerSlotHandler struct {
	attrs []slog.Attr
}

func (h writerSlotHandler) Enabled(_ context.Context, l slog.Level) bool {
	return l >= logLevel.Level()
}

func (h writerSlotHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return writerSlotHandler{attrs: append(append([]slog.Attr{}, h.attrs...), attrs...)}
}

func (h writerSlotHandler) WithGroup(name string) slog.Handler {
	return h
}

func (h writerSlotHandler) Handle(ctx context.Context, r slog.Record) error {
	w, ok := logWriter.Load().(slog.Handler)
	if !ok {
		return nil
	}
	if len(h.attrs) > 0 {
		w = w.WithAttrs(h.attrs)
	}
	return w.Handle(ctx, r)
}

func InitLogging(ctx context.Context) {
	logLevel.Set(slog.LevelInfo)
	if EnvConfig.Debug {
		logLevel.Set(slog.LevelDebug)
	}

	// Create / open log file in AppDir folder. Console output is NOT written
	// here on purpose: stdout is owned by the OTel stdoutlog exporter below
	// slog (slog -> OTel -> stdout), the only code allowed to write stdout
	// directly being the exporters under go.opentelemetry.io/otel/exporters/stdout.
	lfile, err := os.OpenFile(AppDir+"/xbvr.log", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0666)
	if err == nil {
		logWriter.Store(slog.NewTextHandler(lfile, &slog.HandlerOptions{Level: logLevel}))
	} else {
		slog.WarnContext(ctx, "Failed to log to file, falling back to stderr", "error", err)
		logWriter.Store(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: logLevel}))
	}

	// The fanout is the single slog handler everything flows through. The
	// OTel leg connects slog to the pipeline set up in pkg/otel; the otelslog
	// handler resolves the global logger provider, which setupOTelSDK has
	// already installed by the time InitLogging runs.
	slog.SetDefault(slog.New(&fanoutHandler{otel: otelslog.NewHandler("XBVR")}))

	// Route the stdlib log package itself through slog. This catches every
	// library that logs through the stdlib default logger without offering
	// an injectable logger (net/http server errors, koding/websocketproxy,
	// marcsauter/single, ...).
	log.SetFlags(0)
	log.SetOutput(StdLogBridge{Source: "stdlog", Level: slog.LevelInfo}.Writer())

	// OTel SDK self-diagnostics (e.g. exporter failures) go through slog as
	// well, but only to the file writer leg — feeding them back into the
	// OTel leg would recurse when the log exporter itself is failing.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		otelErrorLogger.Error("OpenTelemetry SDK error", "error", err, "source", "otel")
	}))
}
