package server

import (
	"context"
	"testing"

	. "github.com/xbapps/xbvr/pkg/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Each cron execution is its own trace: newCronSpan starts a fresh root (no
// parent, no links) even when a span is active in the incoming context, so
// the cron job span is the trace root and everything in the execution nests
// below it.
func TestNewCronSpanStartsOwnTrace(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	orig := XBVRTrace
	XBVRTrace = tp.Tracer("xbvr-reloaded")
	t.Cleanup(func() { XBVRTrace = orig })

	ctx, parent := XBVRTrace.Start(context.Background(), "test.setup")
	cronCtx, cronSpan := newCronSpan(ctx, "server.testCron")
	_ = cronCtx
	parent.End()
	cronSpan.End()

	if cronSpan.SpanContext().TraceID() == parent.SpanContext().TraceID() {
		t.Fatal("cron span must start a new trace, got the caller's")
	}

	var recorded sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "server.testCron" {
			recorded = s
		}
	}
	if recorded == nil {
		t.Fatal("cron span not recorded")
	}
	if recorded.Parent().IsValid() {
		t.Fatalf("cron span must be a root, got parent %v", recorded.Parent())
	}
	if len(recorded.Links()) != 0 {
		t.Fatalf("cron span must not carry links, got %v", recorded.Links())
	}
}
