// Package backup performs full physical/logical database backups into a
// subdirectory of the application data directory. Backups are created
// automatically before the startup migrations run so a corrupt or half-applied
// migration can be recovered from, and can be enumerated/removed through the
// API.
package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/xo/dburl"

	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
)

const prefix = "xbvr-backup-"

// nameRe matches only backup files created by this package, guarding the API's
// delete-by-name endpoint against path traversal / arbitrary file removal.
var nameRe = regexp.MustCompile(`^` + prefix + `[\w.-]+\.(db|sql)$`)

// BackupInfo describes a stored backup file.
type BackupInfo struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
	Driver    string    `json:"driver"`
}

func fileOf(name string) string { return filepath.Join(common.BackupDir, name) }

// Create writes a full backup of the configured database into the backups
// directory and returns its metadata. It is best-effort: a failure to produce
// a backup should never prevent startup, so callers treat the error as a
// warning.
func Create(ctx context.Context) (ret1 BackupInfo, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "backup.Create")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	conn := models.GetDBConn(ctx)

	ts := time.Now().UTC().Format("20060102T150405Z")
	var filename string
	var driver string

	switch conn.Driver {
	case "sqlite3":
		driver = "sqlite"
		filename = prefix + ts + ".db"
		if err := sqliteBackup(ctx, fileOf(filename)); err != nil {
			return BackupInfo{}, fmt.Errorf("sqlite backup: %w", err)
		}
	case "mysql":
		driver = "mysql"
		filename = prefix + ts + ".sql"
		if err := mysqlDump(ctx, conn, fileOf(filename)); err != nil {
			return BackupInfo{}, fmt.Errorf("mysqldump: %w", err)
		}
	default:
		return BackupInfo{}, fmt.Errorf("unsupported database driver %q", conn.Driver)
	}

	return infoOf(filename, driver)
}

// sqliteBackup snapshots the database with VACUUM INTO (built into the bundled
// SQLite >= 3.27), which produces a consistent on-disk copy without needing the
// sqlite3 CLI.
func sqliteBackup(ctx context.Context, dst string) error {
	db, err := models.GetCommonDB(ctx)
	if err != nil {
		return err
	}
	// The destination is always a simple filename under BackupDir, safe to
	// interpolate as a quoted SQL string literal.
	quoted := "'" + strings.ReplaceAll(filepath.ToSlash(dst), "'", "''") + "'"
	return db.Exec("VACUUM INTO " + quoted).Error
}

// mysqlDump shells out to mysqldump using the connection details parsed from
// the configured DATABASE_URL.
func mysqlDump(ctx context.Context, conn *dburl.URL, dst string) error {
	host := conn.Hostname()
	if host == "" {
		host = "localhost"
	}
	port := conn.Port()
	if port == "" {
		port = "3306"
	}
	user := conn.User.Username()
	pass, _ := conn.User.Password()
	dbname := strings.TrimPrefix(conn.Path, "/")

	cmd := exec.CommandContext(ctx, "mysqldump",
		"--host="+host, "--port="+port, "--user="+user, "--password="+pass,
		"--single-transaction", "--databases", dbname)

	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	var stderr strings.Builder
	cmd.Stdout = f
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mysqldump failed: %w: %s", err, stderr.String())
	}
	return nil
}

// List enumerates the stored backups, newest first.
func List(ctx context.Context) (ret1 []BackupInfo, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "backup.List")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	if err := os.MkdirAll(common.BackupDir, os.ModePerm); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(common.BackupDir)
	if err != nil {
		return nil, err
	}

	var out []BackupInfo
	for _, e := range entries {
		if e.IsDir() || !nameRe.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, BackupInfo{
			Name:      e.Name(),
			Size:      info.Size(),
			CreatedAt: info.ModTime(),
			Driver:    driverOf(e.Name()),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

// Delete removes a backup by name. Names are strictly validated to match this
// package's own files, preventing path traversal or removal of unrelated files.
func Delete(ctx context.Context, name string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "backup.Delete")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	if !nameRe.MatchString(name) || strings.ContainsAny(name, `/\`) {
		return errors.New("invalid backup name")
	}
	return os.Remove(fileOf(name))
}

// RetentionPeriods lists the selectable automatic-backup cleanup periods in
// days. 0 disables automatic cleanup ("Never").
var RetentionPeriods = []int{0, 1, 3, 7, 14, 30, 90}

// IsValidRetentionDays reports whether days is a selectable cleanup period.
func IsValidRetentionDays(days int) bool {
	for _, d := range RetentionPeriods {
		if d == days {
			return true
		}
	}
	return false
}

// Cleanup removes app-created backup files older than retentionDays.
// retentionDays <= 0 disables cleanup. Only files matching this package's
// backup naming pattern are considered, so unrelated files in BackupDir are
// never touched. Returns the number of files removed.
func Cleanup(ctx context.Context, retentionDays int) (retCount int, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "backup.Cleanup")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	if retentionDays <= 0 {
		return 0, nil
	}
	backups, err := List(ctx)
	if err != nil {
		return 0, err
	}
	cutoff := time.Now().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	var errs []error
	removed := 0
	for _, b := range backups {
		if !b.CreatedAt.Before(cutoff) {
			continue
		}
		if err := Delete(ctx, b.Name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.Name, err))
			continue
		}
		removed++
	}
	if removed > 0 {
		slog.InfoContext(ctx, "Removed expired database backups", "removed", removed, "retention_days", retentionDays)
	}
	return removed, errors.Join(errs...)
}

func infoOf(name, driver string) (BackupInfo, error) {
	st, err := os.Stat(fileOf(name))
	if err != nil {
		return BackupInfo{}, err
	}
	return BackupInfo{Name: name, Size: st.Size(), CreatedAt: st.ModTime(), Driver: driver}, nil
}

func driverOf(name string) string {
	if strings.HasSuffix(name, ".sql") {
		return "mysql"
	}
	return "sqlite"
}
