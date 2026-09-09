package otel

import (
	"context"
	"fmt"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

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
