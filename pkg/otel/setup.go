package otel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutlog"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/trace"
	"golang.org/x/sys/unix"

	"github.com/xbapps/xbvr/pkg/common"
)

// setupOTelSDK bootstraps the OpenTelemetry pipeline.
// If it does not return an error, make sure to call shutdown for proper cleanup.
func setupOTelSDK(ctx context.Context) (func(context.Context) error, error) {
	var shutdownFuncs []func(context.Context) error
	var err error

	// shutdown calls cleanup functions registered via shutdownFuncs.
	// The errors from the calls are joined.
	// Each registered cleanup will be invoked once.
	shutdown := func(ctx context.Context) error {
		var err error
		for _, fn := range shutdownFuncs {
			err = errors.Join(err, fn(ctx))
		}
		shutdownFuncs = nil
		return err
	}

	// handleErr calls shutdown for cleanup and makes sure that all errors are returned.
	handleErr := func(inErr error) {
		err = errors.Join(inErr, shutdown(ctx))
	}

	// Set up propagator.
	prop := newPropagator()
	otel.SetTextMapPropagator(prop)

	// Set up trace provider.
	tracerProvider, err := newTracerProvider()
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	shutdownFuncs = append(shutdownFuncs, tracerProvider.Shutdown)
	otel.SetTracerProvider(tracerProvider)

	// Set up meter provider.
	meterProvider, err := newMeterProvider()
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	shutdownFuncs = append(shutdownFuncs, meterProvider.Shutdown)
	otel.SetMeterProvider(meterProvider)

	// Set up logger provider.
	loggerProvider, err := newLoggerProvider()
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	shutdownFuncs = append(shutdownFuncs, loggerProvider.Shutdown)
	global.SetLoggerProvider(loggerProvider)

	// slog -> OTel -> stdoutlog exporter -> stdout is the single slog pipeline.
	slog.SetDefault(otelslog.NewLogger("XBVR"))

	// Route the stdlib log package itself through slog. This catches every
	// library that logs through the stdlib default logger without offering an
	// injectable logger (net/http server errors, ...).
	log.SetFlags(0)
	log.SetOutput(common.StdLogBridge{Source: "stdlog", Level: slog.LevelInfo}.Writer())

	// OTel SDK self-diagnostics (e.g. exporter failures) go straight to stderr,
	// NOT back through slog/OTel — feeding them into the log exporter would
	// recurse when the exporter itself is the thing failing.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		_, _ = fmt.Fprintf(os.Stderr, "OpenTelemetry SDK error: %v\n", err)
	}))

	return shutdown, err
}

func newPropagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	)
}

func newTracerProvider() (*trace.TracerProvider, error) {
	f, err := newNDJSONFile("/tmp/xbvr-traces.ndjson")
	if err != nil {
		return nil, err
	}
	traceExporter, err := stdouttrace.New(stdouttrace.WithWriter(f))
	if err != nil {
		return nil, err
	}

	tracerProvider := trace.NewTracerProvider(
		trace.WithBatcher(traceExporter,
			trace.WithBatchTimeout(5*time.Second)),
	)
	return tracerProvider, nil
}

func newMeterProvider() (*metric.MeterProvider, error) {
	f, err := newNDJSONFile("/tmp/xbvr-metrics.ndjson")
	if err != nil {
		return nil, err
	}
	metricExporter, err := stdoutmetric.New(stdoutmetric.WithWriter(f))
	if err != nil {
		return nil, err
	}

	meterProvider := metric.NewMeterProvider(
		metric.WithReader(metric.NewPeriodicReader(metricExporter,
			metric.WithInterval(15*time.Second))),
	)
	return meterProvider, nil
}

// ndjsonFile is a finalizer-free sink backed by a raw file descriptor. The
// exporters hand it to sdk background goroutines (the trace batcher and the
// periodic metric reader) that keep writing for the lifetime of the process.
// Go's *os.File installs a runtime finalizer that closes its descriptor when
// the internal file struct is collected; on the current Go toolchain that
// finalizer can fire on a file that is still in use, turning every later write
// into "write ... bad file descriptor". Writing straight through a raw fd
// avoids that lifecycle entirely (verified: raw fds survive GCs that kill
// equivalent *os.File handles).
type ndjsonFile struct {
	mu   sync.Mutex
	name string
	fd   int
}

func newNDJSONFile(name string) (*ndjsonFile, error) {
	fd, err := unix.Open(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	return &ndjsonFile{name: name, fd: fd}, nil
}

func (f *ndjsonFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fd < 0 {
		return 0, os.ErrClosed
	}
	n, err := unix.Write(f.fd, p)
	if err != nil {
		return n, &os.PathError{Op: "write", Path: f.name, Err: err}
	}
	return n, nil
}

func (f *ndjsonFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fd < 0 {
		return os.ErrClosed
	}
	err := unix.Close(f.fd)
	f.fd = -1
	if err != nil {
		return &os.PathError{Op: "close", Path: f.name, Err: err}
	}
	return nil
}

var _ io.Writer = (*ndjsonFile)(nil)

func newLoggerProvider() (*sdklog.LoggerProvider, error) {
	f, err := newNDJSONFile("/tmp/xbvr-log.ndjson")
	if err != nil {
		return nil, err
	}
	logExporter, err := stdoutlog.New(stdoutlog.WithWriter(f))
	if err != nil {
		return nil, err
	}

	loggerProvider := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter)),
	)
	return loggerProvider, nil
}

// FatalExit flushes the telemetry pipeline and exits with the given code. Use
// it instead of os.Exit on fatal paths: the OTel SDK processors batch records,
// and a bare os.Exit skips their flush — the very log line explaining a fatal
// error would be dropped (observed: a startup bind failure exited silently).
//
// The flush is bounded at 2s so a wedged exporter cannot hold the process
// open. Safe to call when setup failed (no-op flush).
func FatalExit(ctx context.Context, code int) {
	if shutdownTelemetry != nil {
		flushCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if err := shutdownTelemetry(flushCtx); err != nil {
			// stderr, not slog: the log leg may be the thing that failed.
			fmt.Fprintf(os.Stderr, "OTel shutdown on fatal exit: %v\n", err)
		}
		cancel()
	}
	os.Exit(code)
}
