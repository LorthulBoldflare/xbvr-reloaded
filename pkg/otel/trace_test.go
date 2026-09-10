package otel

import (
	"context"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// DetachedSpan keeps detached goroutine work in the caller's trace (parented
// to the active span) while stripping the caller's cancellation, so work
// spawned from a request outlives the response — without starting a new root
// or carrying links.
func TestDetachedSpanStaysInTraceWithoutCancel(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr))
	orig := XBVRTrace
	XBVRTrace = tp.Tracer("xbvr-reloaded")
	t.Cleanup(func() { XBVRTrace = orig })

	parentCtx, parentCancel := context.WithCancel(context.Background())
	defer parentCancel()
	parentCtx, parentSpan := XBVRTrace.Start(parentCtx, "test.request")
	if parentCtx.Done() == nil {
		t.Fatal("source ctx must be cancellable for this test to mean anything")
	}

	detachedCtx, detachedSpan := DetachedSpan(parentCtx, "test.worker")
	parentSpan.End()
	detachedSpan.End()

	if detachedCtx.Done() != nil {
		t.Fatal("DetachedSpan ctx must strip cancellation")
	}
	if got := detachedSpan.SpanContext().TraceID(); got != parentSpan.SpanContext().TraceID() {
		t.Fatalf("detached span trace = %v, want caller trace %v", got, parentSpan.SpanContext().TraceID())
	}

	var worker sdktrace.ReadOnlySpan
	for _, s := range sr.Ended() {
		if s.Name() == "test.worker" {
			worker = s
		}
	}
	if worker == nil {
		t.Fatal("worker span not recorded")
	}
	if got := worker.Parent(); got.TraceID() != parentSpan.SpanContext().TraceID() || got.SpanID() != parentSpan.SpanContext().SpanID() {
		t.Fatalf("worker parent = %v, want %v", got, parentSpan.SpanContext())
	}
	if len(worker.Links()) != 0 {
		t.Fatalf("worker must not carry links, got %v", worker.Links())
	}
}
