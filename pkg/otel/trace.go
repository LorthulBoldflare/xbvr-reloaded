package otel

import (
	"context"
	"fmt"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

// DetachedSpan starts a span for detached background work — a goroutine that
// outlives the context it was spawned from (a task triggered by an API call,
// an MCP tool, or a migration body). The span stays in the caller's trace: it
// parents to the span active in ctx. The returned context carries no
// cancellation from ctx (values, including the span, are preserved), so the
// work is not cancelled when the triggering request completes. Use it at the
// goroutine boundary whenever a request context is handed to work that
// outlives the request.
func DetachedSpan(ctx context.Context, name string) (context.Context, trace.Span) {
	return XBVRTrace.Start(context.WithoutCancel(ctx), name)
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
