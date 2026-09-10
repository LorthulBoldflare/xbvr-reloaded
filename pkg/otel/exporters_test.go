package otel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// mapGetenv returns a getenv function backed by the given map.
func mapGetenv(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

// recordingProbe returns a probe function that records probed URLs and reports
// alive for a given set of URLs.
func recordingProbe(alive map[string]bool) (func(context.Context, string) bool, *[]string) {
	var probed []string
	return func(_ context.Context, u string) bool {
		probed = append(probed, u)
		return alive[u]
	}, &probed
}

func mustResolve(t *testing.T, env map[string]string, probe func(context.Context, string) bool) signalExporters {
	t.Helper()
	out, err := resolveExporters(context.Background(), mapGetenv(env), probe)
	if err != nil {
		t.Fatalf("resolveExporters(%v) unexpected error: %v", env, err)
	}
	return out
}

func TestResolveExportersDefaultNoReceiver(t *testing.T) {
	probe, probed := recordingProbe(map[string]bool{})
	out := mustResolve(t, map[string]string{}, probe)

	if len(out.traces) != 0 {
		t.Errorf("traces = %+v, want noop", out.traces)
	}
	if len(out.metrics) != 0 {
		t.Errorf("metrics = %+v, want noop", out.metrics)
	}
	wantLogs := []exporterChoice{{kind: exporterConsole}}
	if !slices.Equal(out.logs, wantLogs) {
		t.Errorf("logs = %+v, want %+v", out.logs, wantLogs)
	}
	if !slices.Equal(*probed, []string{
		"http://localhost:4318/v1/traces",
		"http://localhost:4318/v1/metrics",
		"http://localhost:4318/v1/logs",
	}) {
		t.Errorf("probed URLs = %v", *probed)
	}
}

func TestResolveExportersDefaultAllAlive(t *testing.T) {
	env := map[string]bool{
		"http://localhost:4318/v1/traces":  true,
		"http://localhost:4318/v1/metrics": true,
		"http://localhost:4318/v1/logs":    true,
	}
	probe, _ := recordingProbe(env)
	out := mustResolve(t, map[string]string{}, probe)

	if want := []exporterChoice{{kind: exporterOTLP, endpoint: "http://localhost:4318/v1/traces"}}; !slices.Equal(out.traces, want) {
		t.Errorf("traces = %+v, want %+v", out.traces, want)
	}
	if want := []exporterChoice{{kind: exporterOTLP, endpoint: "http://localhost:4318/v1/metrics"}}; !slices.Equal(out.metrics, want) {
		t.Errorf("metrics = %+v, want %+v", out.metrics, want)
	}
	if want := []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP, endpoint: "http://localhost:4318/v1/logs"}}; !slices.Equal(out.logs, want) {
		t.Errorf("logs = %+v, want %+v", out.logs, want)
	}
}

func TestResolveExportersPartialProbe(t *testing.T) {
	// A traces-only receiver (e.g. Jaeger).
	probe, _ := recordingProbe(map[string]bool{
		"http://localhost:4318/v1/traces": true,
	})
	out := mustResolve(t, map[string]string{}, probe)

	if want := []exporterChoice{{kind: exporterOTLP, endpoint: "http://localhost:4318/v1/traces"}}; !slices.Equal(out.traces, want) {
		t.Errorf("traces = %+v, want %+v", out.traces, want)
	}
	if len(out.metrics) != 0 {
		t.Errorf("metrics = %+v, want noop", out.metrics)
	}
	if want := []exporterChoice{{kind: exporterConsole}}; !slices.Equal(out.logs, want) {
		t.Errorf("logs = %+v, want %+v", out.logs, want)
	}
}

func TestResolveExportersExplicitEndpointSkipsProbe(t *testing.T) {
	probe, probed := recordingProbe(map[string]bool{})
	out := mustResolve(t, map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318",
	}, probe)

	// Generic endpoint applies to every signal; logs keep a stdout leg.
	if want := []exporterChoice{{kind: exporterOTLP}}; !slices.Equal(out.traces, want) {
		t.Errorf("traces = %+v, want %+v", out.traces, want)
	}
	if want := []exporterChoice{{kind: exporterOTLP}}; !slices.Equal(out.metrics, want) {
		t.Errorf("metrics = %+v, want %+v", out.metrics, want)
	}
	if want := []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP}}; !slices.Equal(out.logs, want) {
		t.Errorf("logs = %+v, want %+v", out.logs, want)
	}
	if len(*probed) != 0 {
		t.Errorf("probe must not run when an endpoint is configured, probed %v", *probed)
	}
}

func TestResolveExportersPerSignalEndpoint(t *testing.T) {
	probe, probed := recordingProbe(map[string]bool{})
	out := mustResolve(t, map[string]string{
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT": "http://collector:4317/logs",
	}, probe)

	// Logs use the explicit endpoint (stdout + otlp, no probe).
	if want := []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP}}; !slices.Equal(out.logs, want) {
		t.Errorf("logs = %+v, want %+v", out.logs, want)
	}
	// Traces/metrics are still unconfigured -> probed.
	if !slices.Equal(*probed, []string{
		"http://localhost:4318/v1/traces",
		"http://localhost:4318/v1/metrics",
	}) {
		t.Errorf("probed URLs = %v (logs endpoint must skip the logs probe)", *probed)
	}
}

func TestResolveExportersExplicitValues(t *testing.T) {
	cases := []struct {
		name     string
		env      map[string]string
		explicit string // signal whose exporter is explicitly set; its probe must be skipped
		want     func(signalExporters) bool
	}{
		{
			name:     "trace console",
			env:      map[string]string{"OTEL_TRACES_EXPORTER": "console"},
			explicit: "traces",
			want: func(o signalExporters) bool {
				return slices.Equal(o.traces, []exporterChoice{{kind: exporterConsole}})
			},
		},
		{
			name:     "metrics file",
			env:      map[string]string{"OTEL_METRICS_EXPORTER": "file"},
			explicit: "metrics",
			want: func(o signalExporters) bool {
				return slices.Equal(o.metrics, []exporterChoice{{kind: exporterFile}})
			},
		},
		{
			name:     "log file only",
			env:      map[string]string{"OTEL_LOGS_EXPORTER": "file"},
			explicit: "logs",
			want: func(o signalExporters) bool {
				return slices.Equal(o.logs, []exporterChoice{{kind: exporterFile}})
			},
		},
		{
			name:     "log none",
			env:      map[string]string{"OTEL_LOGS_EXPORTER": "none"},
			explicit: "logs",
			want: func(o signalExporters) bool {
				return len(o.logs) == 0
			},
		},
		{
			name:     "log otlp explicit tees to stdout",
			env:      map[string]string{"OTEL_LOGS_EXPORTER": "otlp"},
			explicit: "logs",
			want: func(o signalExporters) bool {
				return slices.Equal(o.logs, []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP}})
			},
		},
		{
			name:     "trace otlp no endpoint uses env config",
			env:      map[string]string{"OTEL_TRACES_EXPORTER": "otlp"},
			explicit: "traces",
			want: func(o signalExporters) bool {
				return slices.Equal(o.traces, []exporterChoice{{kind: exporterOTLP}})
			},
		},
		{
			name: "exporter var beats endpoint",
			env: map[string]string{
				"OTEL_TRACES_EXPORTER":               "console",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://collector:4318",
			},
			explicit: "traces",
			want: func(o signalExporters) bool {
				return slices.Equal(o.traces, []exporterChoice{{kind: exporterConsole}})
			},
		},
		{
			name:     "case insensitive",
			env:      map[string]string{"OTEL_LOGS_EXPORTER": "FiLe"},
			explicit: "logs",
			want: func(o signalExporters) bool {
				return slices.Equal(o.logs, []exporterChoice{{kind: exporterFile}})
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			probe, probed := recordingProbe(map[string]bool{})
			out := mustResolve(t, tc.env, probe)
			if !tc.want(out) {
				t.Errorf("got %+v", out)
			}
			// The explicitly configured signal must not have been probed.
			explicitURL := "http://localhost:4318/v1/" + tc.explicit
			if slices.Contains(*probed, explicitURL) {
				t.Errorf("explicit %s config must not probe %s, probed %v", tc.explicit, explicitURL, *probed)
			}
		})
	}
}

func TestResolveExportersUnknownExporterErrors(t *testing.T) {
	_, err := resolveExporters(context.Background(), mapGetenv(map[string]string{
		"OTEL_TRACES_EXPORTER": "zipkin",
	}), func(context.Context, string) bool { return false })
	if err == nil {
		t.Fatal("expected error for unknown exporter, got nil")
	}
	if !strings.Contains(err.Error(), "OTEL_TRACES_EXPORTER") {
		t.Errorf("error should mention the offending var, got %v", err)
	}
}

func TestResolveExportersWhitespaceTreatedAsUnset(t *testing.T) {
	probe, _ := recordingProbe(map[string]bool{
		"http://localhost:4318/v1/traces":  true,
		"http://localhost:4318/v1/metrics": true,
		"http://localhost:4318/v1/logs":    true,
	})
	out := mustResolve(t, map[string]string{"OTEL_LOGS_EXPORTER": "  "}, probe)
	if want := []exporterChoice{{kind: exporterConsole}, {kind: exporterOTLP, endpoint: "http://localhost:4318/v1/logs"}}; !slices.Equal(out.logs, want) {
		t.Errorf("logs = %+v, want %+v", out.logs, want)
	}
}

func TestProbeOTLPEndpoint(t *testing.T) {
	type attempt struct {
		contentType string
		bodyLen     int
	}
	// attemptRecorder returns a handler that answers with the given status
	// codes per attempt (the last code repeats) and a func listing attempts.
	attemptRecorder := func(codes ...int) (http.HandlerFunc, func() []attempt) {
		var mu sync.Mutex
		var got []attempt
		return func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			b, _ := io.ReadAll(r.Body)
			got = append(got, attempt{r.Header.Get("Content-Type"), len(b)})
			i := len(got) - 1
			if i >= len(codes) {
				i = len(codes) - 1
			}
			mu.Unlock()
			w.WriteHeader(codes[i])
		}, func() []attempt {
			mu.Lock()
			defer mu.Unlock()
			return append([]attempt(nil), got...)
		}
	}

	t.Run("protobuf 200 is alive, single empty protobuf attempt", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusOK)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if !probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected alive for protobuf 200")
		}
		attempts := got()
		if len(attempts) != 1 {
			t.Fatalf("attempts = %+v, want exactly one", attempts)
		}
		if attempts[0].contentType != "application/x-protobuf" || attempts[0].bodyLen != 0 {
			t.Errorf("first attempt = %+v, want empty application/x-protobuf", attempts[0])
		}
	})

	t.Run("400 triggers JSON retry", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusBadRequest, http.StatusOK)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if !probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected alive after JSON retry")
		}
		if attempts := got(); len(attempts) != 2 || attempts[1].contentType != "application/json" {
			t.Errorf("attempts = %+v, want protobuf then JSON", attempts)
		}
	})

	t.Run("415 triggers JSON retry", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusUnsupportedMediaType, http.StatusOK)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if !probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected alive after JSON retry")
		}
		if len(got()) != 2 {
			t.Errorf("attempts = %+v, want two", got())
		}
	})

	t.Run("400 on both is not alive", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusBadRequest)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected not alive when both encodings fail")
		}
		if len(got()) != 2 {
			t.Errorf("attempts = %+v, want protobuf + JSON retry", got())
		}
	})

	t.Run("404 is not alive, no retry", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusNotFound)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected not alive for 404")
		}
		if len(got()) != 1 {
			t.Errorf("attempts = %+v, want exactly one (no JSON retry on 404)", got())
		}
	})

	t.Run("401 is not alive, no retry", func(t *testing.T) {
		h, got := attemptRecorder(http.StatusUnauthorized)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected not alive for 401")
		}
		if len(got()) != 1 {
			t.Errorf("attempts = %+v, want exactly one", got())
		}
	})

	t.Run("501 is not alive, no retry", func(t *testing.T) {
		// otel-gui answers 501 "not implemented" for metrics — must stay undetected.
		h, got := attemptRecorder(http.StatusNotImplemented)
		srv := httptest.NewServer(h)
		defer srv.Close()
		if probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected not alive for 501")
		}
		if len(got()) != 1 {
			t.Errorf("attempts = %+v, want exactly one", got())
		}
	})

	t.Run("connection refused is not alive", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		addr := srv.URL
		srv.Close()
		if probeOTLPEndpoint(context.Background(), addr) {
			t.Error("expected not alive after server closed")
		}
	})

	t.Run("timeout is not alive", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(600 * time.Millisecond)
		}))
		defer srv.Close()
		if probeOTLPEndpoint(context.Background(), srv.URL) {
			t.Error("expected not alive on timeout")
		}
	})
}

func TestProviderConstructorsSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	t.Run("noop legs get nil shutdown", func(t *testing.T) {
		tp, tpShutdown, err := newTracerProvider(ctx, nil)
		if err != nil {
			t.Fatalf("tracer: %v", err)
		}
		if tp == nil {
			t.Fatal("traces: provider is nil")
		}
		if tpShutdown != nil {
			t.Fatalf("traces: shutdown = %v, want nil", tpShutdown == nil)
		}
		mp, mpShutdown, err := newMeterProvider(ctx, nil)
		if err != nil {
			t.Fatalf("meter: %v", err)
		}
		if mp == nil {
			t.Fatal("metrics: provider is nil")
		}
		if mpShutdown != nil {
			t.Fatalf("metrics: shutdown = %v, want nil", mpShutdown == nil)
		}
		lp, lpShutdown, err := newLoggerProvider(ctx, nil)
		if err != nil {
			t.Fatalf("logger: %v", err)
		}
		if lp == nil {
			t.Fatal("logs: provider is nil")
		}
		if lpShutdown != nil {
			t.Fatalf("logs: shutdown = %v, want nil", lpShutdown == nil)
		}
	})

	t.Run("console", func(t *testing.T) {
		legs := []exporterChoice{{kind: exporterConsole}}
		for _, tc := range []struct {
			name string
			got  func(context.Context, []exporterChoice) (any, func(context.Context) error, error)
		}{
			{"traces", func(c context.Context, l []exporterChoice) (any, func(context.Context) error, error) {
				p, s, err := newTracerProvider(c, l)
				return p, s, err
			}},
			{"metrics", func(c context.Context, l []exporterChoice) (any, func(context.Context) error, error) {
				p, s, err := newMeterProvider(c, l)
				return p, s, err
			}},
			{"logs", func(c context.Context, l []exporterChoice) (any, func(context.Context) error, error) {
				p, s, err := newLoggerProvider(c, l)
				return p, s, err
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, shutdown, err := tc.got(ctx, legs)
				if err != nil {
					t.Fatalf("construct: %v", err)
				}
				if shutdown == nil {
					t.Fatal("shutdown must not be nil for console leg")
				}
				if err := shutdown(ctx); err != nil {
					t.Fatalf("shutdown: %v", err)
				}
			})
		}
	})

	t.Run("otlp localhost no server required", func(t *testing.T) {
		legs := []exporterChoice{{kind: exporterOTLP, endpoint: "http://localhost:4318/v1/traces"}}
		_, shutdown, err := newTracerProvider(ctx, legs)
		if err != nil {
			t.Fatalf("construct otlp: %v", err)
		}
		if shutdown != nil {
			_ = shutdown(ctx)
		}
	})
}
