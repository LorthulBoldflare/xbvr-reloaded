package otel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutlog"
	"go.opentelemetry.io/otel/exporters/stdout/stdoutmetric"
	"go.opentelemetry.io/otel/exporters/stdout/stdouttrace"
	apilog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/global"
	lognoop "go.opentelemetry.io/otel/log/noop"
	apimetric "go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	apitrace "go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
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

	// Resolve the exporter legs per signal from the environment and the
	// localhost receiver probe. .env values are already visible here because
	// pkg/common's init (godotenv.Load) runs before this package's init via
	// the import chain above.
	exporters, err := resolveExporters(ctx, os.Getenv, probeOTLPEndpoint)
	if err != nil {
		handleErr(err)
		return shutdown, err
	}

	// Set up trace provider.
	tracerProvider, tpShutdown, err := newTracerProvider(ctx, exporters.traces)
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	if tpShutdown != nil {
		shutdownFuncs = append(shutdownFuncs, tpShutdown)
	}
	otel.SetTracerProvider(tracerProvider)

	// Set up meter provider.
	meterProvider, mpShutdown, err := newMeterProvider(ctx, exporters.metrics)
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	if mpShutdown != nil {
		shutdownFuncs = append(shutdownFuncs, mpShutdown)
	}
	otel.SetMeterProvider(meterProvider)

	// Set up logger provider.
	loggerProvider, lpShutdown, err := newLoggerProvider(ctx, exporters.logs)
	if err != nil {
		handleErr(err)
		return shutdown, err
	}
	if lpShutdown != nil {
		shutdownFuncs = append(shutdownFuncs, lpShutdown)
	}
	global.SetLoggerProvider(loggerProvider)

	// slog -> OTel -> exporters is the single slog pipeline.
	slog.SetDefault(otelslog.NewLogger("XBVR"))

	// Emit one summary through the now-live pipeline so the resolved legs
	// (including silent probe results) are visible in the log stream itself.
	slog.InfoContext(ctx, "OpenTelemetry exporters configured",
		"traces", describeLegs(exporters.traces),
		"metrics", describeLegs(exporters.metrics),
		"logs", describeLegs(exporters.logs))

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

func newTracerProvider(ctx context.Context, legs []exporterChoice) (apitrace.TracerProvider, func(context.Context) error, error) {
	if len(legs) == 0 {
		return tracenoop.NewTracerProvider(), nil, nil
	}
	opts := make([]sdktrace.TracerProviderOption, 0, len(legs))
	for _, leg := range legs {
		exp, err := newTraceSpanExporter(ctx, leg)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, sdktrace.WithBatcher(exp,
			sdktrace.WithBatchTimeout(5*time.Second)))
	}
	tp := sdktrace.NewTracerProvider(opts...)
	return tp, tp.Shutdown, nil
}

func newMeterProvider(ctx context.Context, legs []exporterChoice) (apimetric.MeterProvider, func(context.Context) error, error) {
	if len(legs) == 0 {
		return metricnoop.NewMeterProvider(), nil, nil
	}
	opts := make([]sdkmetric.Option, 0, len(legs))
	for _, leg := range legs {
		exp, err := newMetricExporter(ctx, leg)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp,
			sdkmetric.WithInterval(15*time.Second))))
	}
	mp := sdkmetric.NewMeterProvider(opts...)
	return mp, mp.Shutdown, nil
}

func newLoggerProvider(ctx context.Context, legs []exporterChoice) (apilog.LoggerProvider, func(context.Context) error, error) {
	if len(legs) == 0 {
		return lognoop.NewLoggerProvider(), nil, nil
	}
	opts := make([]sdklog.LoggerProviderOption, 0, len(legs))
	for _, leg := range legs {
		exp, err := newLogExporter(ctx, leg)
		if err != nil {
			return nil, nil, err
		}
		opts = append(opts, sdklog.WithProcessor(sdklog.NewBatchProcessor(exp)))
	}
	lp := sdklog.NewLoggerProvider(opts...)
	return lp, lp.Shutdown, nil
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

func newTraceSpanExporter(ctx context.Context, c exporterChoice) (sdktrace.SpanExporter, error) {
	switch c.kind {
	case exporterConsole:
		return stdouttrace.New()
	case exporterFile:
		f, err := newNDJSONFile(tracesNDJSON)
		if err != nil {
			return nil, err
		}
		return stdouttrace.New(stdouttrace.WithWriter(f))
	case exporterOTLP:
		if c.endpoint != "" {
			return otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(c.endpoint))
		}
		return otlptracehttp.New(ctx)
	}
	return nil, fmt.Errorf("unknown trace exporter kind %d", c.kind)
}

func newMetricExporter(ctx context.Context, c exporterChoice) (sdkmetric.Exporter, error) {
	switch c.kind {
	case exporterConsole:
		return stdoutmetric.New()
	case exporterFile:
		f, err := newNDJSONFile(metricsNDJSON)
		if err != nil {
			return nil, err
		}
		return stdoutmetric.New(stdoutmetric.WithWriter(f))
	case exporterOTLP:
		if c.endpoint != "" {
			return otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(c.endpoint))
		}
		return otlpmetrichttp.New(ctx)
	}
	return nil, fmt.Errorf("unknown metric exporter kind %d", c.kind)
}

func newLogExporter(ctx context.Context, c exporterChoice) (sdklog.Exporter, error) {
	switch c.kind {
	case exporterConsole:
		return stdoutlog.New()
	case exporterFile:
		f, err := newNDJSONFile(logsNDJSON)
		if err != nil {
			return nil, err
		}
		return stdoutlog.New(stdoutlog.WithWriter(f))
	case exporterOTLP:
		if c.endpoint != "" {
			return otlploghttp.New(ctx, otlploghttp.WithEndpointURL(c.endpoint))
		}
		return otlploghttp.New(ctx)
	}
	return nil, fmt.Errorf("unknown log exporter kind %d", c.kind)
}

// describeLegs renders the resolved legs for the startup summary log line.
func describeLegs(legs []exporterChoice) string {
	if len(legs) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(legs))
	for _, l := range legs {
		switch l.kind {
		case exporterConsole:
			parts = append(parts, "console")
		case exporterFile:
			parts = append(parts, "file")
		case exporterOTLP:
			if l.endpoint != "" {
				parts = append(parts, "otlp("+l.endpoint+")")
			} else {
				parts = append(parts, "otlp(env)")
			}
		}
	}
	return strings.Join(parts, "+")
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
