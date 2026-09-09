package otel

import (
	"context"
	"fmt"
	"os"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

func init() {
	_, err := setupOTelSDK(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "%+v\n", err)
		os.Exit(1)
	}
	XBVRTrace = otel.Tracer("xbvr-reloaded")
}
