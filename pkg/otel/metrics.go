package otel

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
)

var metricMeter metric.Meter

// Meter returns the shared metric meter resolved from the global provider
// (configured by the exporter resolution in pkg/otel/setup.go, which init runs
// before any consumer of this package). Declare dedicated instruments — with
// descriptions — as package vars in the file that records them, rather than
// maintaining a central metric registry.
func Meter() metric.Meter {
	if metricMeter == nil {
		metricMeter = otel.Meter("xbvr-reloaded")
	}
	return metricMeter
}
