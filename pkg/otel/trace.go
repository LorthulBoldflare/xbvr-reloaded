package otel

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

var XBVRTrace trace.Tracer

func init() {
	XBVRTrace = otel.Tracer("xbvr-reloaded")
}
