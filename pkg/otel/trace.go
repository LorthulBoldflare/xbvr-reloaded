package otel

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

func init() {
	setupOTelSDK(context.Background())
	XBVRTrace = otel.Tracer("xbvr-reloaded")
}
