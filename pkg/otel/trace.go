package otel

import (
	"context"
	"fmt"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

// NewRootSpan starts a new trace root for detached background work (a
// goroutine that outlives the context it was spawned from) and links it back
// to the span active in ctx, so the work stays attributable to its trigger
// without nesting under an already-ended parent. The returned context carries
// no cancellation from ctx (values, including the span, are preserved), so
// detached work is not cancelled when the trigger goes away. Use it at the
// goroutine boundary; never inside request-scoped code.
func NewRootSpan(ctx context.Context, name string) (context.Context, trace.Span) {
	ctx = context.WithoutCancel(ctx)
	prev := trace.SpanFromContext(ctx).SpanContext()
	opts := []trace.SpanStartOption{trace.WithNewRoot()}
	if prev.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: prev}))
	}
	return XBVRTrace.Start(ctx, name, opts...)
}

// shutdownTelemetry is the shutdown function returned by setupOTelSDK. It is
// captured so fatal exit paths (FatalExit) can flush the batch processors
// before os.Exit — an unflushed os.Exit silently drops every buffered log,
// trace and metric record.
var shutdownTelemetry func(context.Context) error

func init() {
	var err error
	shutdownTelemetry, err = setupOTelSDK(context.Background())
	if err != nil {
		// setup failed — nothing was buffered, so there is nothing to flush;
		// plain os.Exit is correct here (FatalExit would be a no-op).
		fmt.Fprintf(os.Stderr, "%+v\n", err)
		os.Exit(1)
	}
	XBVRTrace = otel.Tracer("xbvr-reloaded")
}
