package migrations

import (
	"context"
	"embed"
	"path"

	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
)

// releaseMigrations bundles the release migration data files (scene ID
// remapping lists, ...) into the binary, so a standalone executable can run
// all migrations without xbvr_data being present next to it or in the app
// directory.
//
//go:embed release
var releaseMigrations embed.FS

// readReleaseMigrationFile returns the contents of a bundled release
// migration data file.
func readReleaseMigrationFile(ctx context.Context, filename string) (ret1 []byte, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "migrations.readReleaseMigrationFile")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	return releaseMigrations.ReadFile(path.Join("release", filename))
}
