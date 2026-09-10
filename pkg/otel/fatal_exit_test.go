package otel

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestFatalExitFlushesPipeline guards the bug that motivated FatalExit: a
// bare os.Exit drops every record buffered in the OTel batch processors, so
// fatal startup errors vanished without a trace. The child process emits a
// unique marker log line and exits via FatalExit; the parent asserts the
// marker was flushed to the NDJSON log sink before the process died.
func TestFatalExitFlushesPipeline(t *testing.T) {
	const marker = "fatal-exit-test-marker-9f4c2b7e1d"

	if os.Getenv("XBVR_FATALEXIT_CHILD") == "1" {
		// Child: log the marker, then exit through FatalExit. Exit code 42 is
		// distinctive so the parent can tell FatalExit ran (not a panic).
		ctx := context.Background()
		slog.ErrorContext(ctx, marker)
		FatalExit(ctx, 42)
		return
	}

	// Give the shared log sink a stable baseline: count existing marker
	// occurrences so the assertion tolerates concurrent writers.
	sink := "/tmp/xbvr-log.ndjson"
	countMarker := func() int {
		data, err := os.ReadFile(sink)
		if err != nil {
			return 0
		}
		return strings.Count(string(data), marker)
	}
	before := countMarker()

	cmd := exec.Command(os.Args[0], "-test.run=^TestFatalExitFlushesPipeline$")
	// Pin the child's exporter selections so the marker lands in the file sink
	// regardless of the ambient environment (the default for logs is now
	// stdout/probe, which would break the on-disk assertion).
	cmd.Env = append(os.Environ(),
		"XBVR_FATALEXIT_CHILD=1",
		"OTEL_LOGS_EXPORTER=file",
		"OTEL_TRACES_EXPORTER=none",
		"OTEL_METRICS_EXPORTER=none",
	)
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != 42 {
		t.Fatalf("child exit = %v (code %v), want exit code 42", err, exitErr)
	}

	// The flush happened before os.Exit, so the marker must be on disk the
	// moment the child is reaped — no polling should be necessary.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if countMarker() > before {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("marker %q was not flushed to %s before the child exited", marker, sink)
}
