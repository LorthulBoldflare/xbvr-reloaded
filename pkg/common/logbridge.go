package common

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
)

// StdLogBridge adapts classic stdlib-style loggers — anything with
// Print/Printf/Println — to slog. It satisfies, among others, the
// gammazero/nexus stdlog.StdLog interface (WAMP router and client) and the
// emicklei/go-restful log.StdLogger interface. The slog default logger is
// resolved at call time, so a bridge is safe to construct at any point
// during startup and always lands in the fanout handler once InitLogging
// has installed it. Classic loggers carry no severity or context, so every
// bridged record is emitted at a fixed Level with context.Background() —
// there is no invocation context to carry through these third-party
// Print/Printf/Println interfaces.
type StdLogBridge struct {
	// Source is emitted as the "source" attribute, identifying the bridged
	// library (e.g. "wamp-router", "restful", "stdlog").
	Source string
	// Level is the level all bridged records are emitted at.
	Level slog.Level
	// SkipWamp keeps bridged records off the WAMP "service.log" topic
	// (SkipWampAttr). Set it for the WAMP client library itself and other
	// feedback-prone or high-volume sources.
	SkipWamp bool
}

func (b StdLogBridge) Print(v ...interface{}) {
	b.emit(fmt.Sprint(v...))
}

func (b StdLogBridge) Println(v ...interface{}) {
	b.emit(strings.TrimSuffix(fmt.Sprintln(v...), "\n"))
}

func (b StdLogBridge) Printf(format string, v ...interface{}) {
	b.emit(fmt.Sprintf(format, v...))
}

func (b StdLogBridge) emit(msg string) {
	args := []interface{}{"source", b.Source}
	if b.SkipWamp {
		args = append(args, SkipWampAttr, true)
	}
	slog.Log(context.Background(), b.Level, msg, args...)
}

// Writer returns an io.Writer that emits each newline-terminated write as
// one slog record — suitable for log.SetOutput and golog.SetOutputs.
func (b StdLogBridge) Writer() io.Writer {
	return &bridgeWriter{bridge: b}
}

// bridgeWriter turns a byte stream into per-line slog records, buffering
// partial lines until their newline arrives.
type bridgeWriter struct {
	bridge StdLogBridge
	mu     sync.Mutex
	buf    []byte
}

func (w *bridgeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.bridge.emit(string(w.buf[:i]))
		w.buf = append([]byte(nil), w.buf[i+1:]...)
	}
	return len(p), nil
}

// CronLogBridge adapts robfig/cron's Logger interface to slog. Routine
// messages are emitted at Debug (the previous cron-to-stdout default only
// ever surfaced errors), real errors at Error; cron's alternating
// key/value pairs become slog attributes. cron's Logger carries no context.
type CronLogBridge struct{}

func (CronLogBridge) Info(msg string, keysAndValues ...interface{}) {
	slog.Log(context.Background(), slog.LevelDebug, msg,
		append([]interface{}{"source", "cron"}, keysAndValues...)...)
}

func (CronLogBridge) Error(err error, msg string, keysAndValues ...interface{}) {
	slog.Log(context.Background(), slog.LevelError, msg,
		append([]interface{}{"source", "cron", "error", err}, keysAndValues...)...)
}
