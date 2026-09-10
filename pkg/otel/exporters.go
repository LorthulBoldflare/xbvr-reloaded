package otel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// exporterKind identifies a single exporter leg for a signal.
type exporterKind int

const (
	exporterConsole exporterKind = iota
	exporterFile
	exporterOTLP
)

// exporterChoice is one exporter leg for a signal. endpoint is only set for
// OTLP legs whose target was resolved by the localhost probe (a full URL
// including the signal path). An empty endpoint on an OTLP leg means "configure
// from the OTEL_EXPORTER_OTLP_* environment" — headers, per-signal endpoint and
// TLS are then handled by the SDK constructor itself.
type exporterChoice struct {
	kind     exporterKind
	endpoint string
}

// signalExporters holds the resolved exporter legs per signal. An empty slice
// means that signal gets a noop provider.
type signalExporters struct {
	traces  []exporterChoice
	metrics []exporterChoice
	logs    []exporterChoice
}

const (
	tracesNDJSON  = "/tmp/xbvr-traces.ndjson"
	metricsNDJSON = "/tmp/xbvr-metrics.ndjson"
	logsNDJSON    = "/tmp/xbvr-log.ndjson"

	// localOTLPBase is the default OTLP/HTTP receiver endpoint used by the
	// localhost probe (port 4318 is the OTLP/HTTP default).
	localOTLPBase = "http://localhost:4318"
)

// envVal returns the first non-empty (trimmed) value of the given keys, or "".
func envVal(getenv func(string) string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// resolveExporters resolves, per signal, the exporter legs to build. Explicit
// configuration (an OTEL_<SIG>_EXPORTER selection, or an OTLP endpoint) always
// wins and is never probed; unconfigured signals probe the localhost receiver
// and fall back to noop (traces/metrics) or stdout (logs).
func resolveExporters(ctx context.Context, getenv func(string) string, probe func(context.Context, string) bool) (signalExporters, error) {
	var out signalExporters
	var err error

	if out.traces, err = resolveSignal(ctx, getenv, probe, "TRACES"); err != nil {
		return out, err
	}
	if out.metrics, err = resolveSignal(ctx, getenv, probe, "METRICS"); err != nil {
		return out, err
	}
	if out.logs, err = resolveSignal(ctx, getenv, probe, "LOGS"); err != nil {
		return out, err
	}
	return out, nil
}

// resolveSignal implements the per-signal resolution matrix:
//
//	explicit OTEL_<SIG>_EXPORTER: console | file | none | otlp  (never probed)
//	else explicit endpoint                        -> otlp       (never probed)
//	else unconfigured: probe localhost            -> otlp | noop | stdout
//
// signal is the uppercase signal name ("TRACES"|"METRICS"|"LOGS"); its
// lowercase form doubles as the OTLP signal path segment.
func resolveSignal(ctx context.Context, getenv func(string) string, probe func(context.Context, string) bool, signal string) ([]exporterChoice, error) {
	isLogs := signal == "LOGS"

	switch strings.ToLower(envVal(getenv, "OTEL_"+signal+"_EXPORTER")) {
	case "console":
		return []exporterChoice{{kind: exporterConsole}}, nil
	case "file":
		return []exporterChoice{{kind: exporterFile}}, nil
	case "none":
		return nil, nil
	case "otlp":
		if isLogs {
			return []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP}}, nil
		}
		return []exporterChoice{{kind: exporterOTLP}}, nil
	case "":
		// fall through to endpoint detection / probe
	default:
		return nil, fmt.Errorf("unsupported OTEL_%s_EXPORTER value %q (want console, file, otlp or none)", signal, envVal(getenv, "OTEL_"+signal+"_EXPORTER"))
	}

	if envVal(getenv, "OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT", "OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		// Explicit endpoint: ALWAYS use it, never probe, no fallback. Logs keep
		// their stdout leg on top of the configured endpoint.
		if isLogs {
			return []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP}}, nil
		}
		return []exporterChoice{{kind: exporterOTLP}}, nil
	}

	// Unconfigured: probe the localhost receiver for this signal.
	url := localOTLPBase + "/v1/" + strings.ToLower(signal)
	alive := probe(ctx, url)
	if isLogs {
		legs := []exporterChoice{{kind: exporterConsole}}
		if alive {
			legs = append(legs, exporterChoice{kind: exporterOTLP, endpoint: url})
		}
		return legs, nil
	}
	if alive {
		return []exporterChoice{{kind: exporterOTLP, endpoint: url}}, nil
	}
	return nil, nil
}

// probeOTLPEndpoint reports whether an OTLP/HTTP receiver accepts the given
// signal at url. It POSTs an empty export request and treats any 2xx response
// as "alive".
//
// The primary attempt uses binary protobuf (application/x-protobuf) with an
// empty body: an empty export message serializes to zero bytes, and protobuf
// is the one encoding every OTLP/HTTP receiver MUST support — JSON is optional
// and some receivers reject structurally incomplete JSON probes (observed:
// otel-gui answers 400 "missing resourceLogs" to "{}" but 200 to an empty
// protobuf body). A 400/415 response is therefore retried once with JSON
// before giving up, in case the receiver only speaks JSON.
//
// Everything else counts as "not alive": transport errors (nothing listening),
// 404 (the receiver does not serve this signal — that is what makes per-signal
// detection work), 401/403 (auth required; unauthenticated exports would fail
// anyway) and 5xx (e.g. 501 "not implemented"). The check is intentionally
// strict: a false negative simply costs telemetry, while a false positive
// points a failing exporter at a dead endpoint and spams stderr. Both attempts
// share one 400ms deadline.
func probeOTLPEndpoint(ctx context.Context, url string) bool {
	ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()

	code, err := probeRoundTrip(ctx, url, "application/x-protobuf", http.NoBody)
	if err != nil {
		return false
	}
	switch {
	case code/100 == 2:
		return true
	case code == http.StatusBadRequest, code == http.StatusUnsupportedMediaType:
		// The endpoint exists but rejected the protobuf probe; retry with JSON.
	default:
		return false
	}

	code, err = probeRoundTrip(ctx, url, "application/json", strings.NewReader("{}"))
	return err == nil && code/100 == 2
}

// probeRoundTrip POSTs body to url with the given Content-Type and returns the
// response status code, draining the body so the connection can be reused.
func probeRoundTrip(ctx context.Context, url, contentType string, body io.Reader) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}
