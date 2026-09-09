package common

import (
	"log/slog"
	"os"

	"github.com/joho/godotenv"
	"github.com/kelseyhightower/envconfig"
)

var (
	DATABASE_URL    = ""
	CurrentVersion  = ""
)

type EnvConfigSpec struct {
	Debug                bool   `envconfig:"DEBUG" default:"false"`
	DebugRequests        bool   `envconfig:"DEBUG_REQUESTS" default:"false"`
	DebugSQL             bool   `envconfig:"DEBUG_SQL" default:"false"`
	UIUsername           string `envconfig:"UI_USERNAME" required:"false"`
	UIPassword           string `envconfig:"UI_PASSWORD" required:"false"`
	NoAPIAuth            bool   `envconfig:"XBVR_NO_API_AUTH" default:"false"`
	DatabaseURL          string `envconfig:"DATABASE_URL" required:"false" default:""`
	WebPort              int    `envconfig:"XBVR_WEB_PORT" required:"false" default:"0"`
	PublicURL            string `envconfig:"XBVR_PUBLIC_URL" required:"false" default:""`
	DBConnectionPoolSize int    `envconfig:"DB_CONNECTION_POOL_SIZE" required:"false" default:"0"`
	ConcurrentScrapers   int    `envconfig:"CONCURRENT_SCRAPERS" required:"false" default:"9999"`
}

var EnvConfig EnvConfigSpec

func init() {
	godotenv.Load()

	err := envconfig.Process("", &EnvConfig)
	if err != nil {
		// pre-main: no operation context exists yet. This stays os.Exit rather
		// than otel.FatalExit: pkg/common cannot import pkg/otel (import cycle),
		// and this init runs before the OTel pipeline exists, so there is
		// nothing buffered to flush anyway.
		slog.Error(err.Error())
		os.Exit(1)
	}
}
