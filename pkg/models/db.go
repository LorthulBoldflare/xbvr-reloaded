package models

import (
	"context"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/thoas/go-funk"
	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xo/dburl"
	"gorm.io/driver/mysql"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

var dbConn *dburl.URL
var supportedDB = []string{"mysql", "sqlite3"}

var (
	commonConnection *gorm.DB
	commonConnMu     sync.Mutex
)

func parseDBConnString(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.parseDBConnString")
	defer span.End()
	var err error
	dbConn, err = dburl.Parse(common.DATABASE_URL)
	if err != nil {
		slog.ErrorContext(ctx, "Error parsing database connection", "url", common.DATABASE_URL, "error", err)
		os.Exit(1)
	}
	if !funk.Contains(supportedDB, dbConn.Driver) {
		slog.ErrorContext(ctx, "Unsupported database", "database", dbConn.Short())
		os.Exit(1)
	}
}

func GetDBConn(ctx context.Context) *dburl.URL {
	ctx, span := XBVRTrace.Start(ctx, "models.GetDBConn")
	defer span.End()
	return dbConn
}

// newDialector builds the gorm dialector for the configured database driver.
func newDialector(ctx context.Context, driver, dsn string) gorm.Dialector {
	switch driver {
	case "mysql":
		// The gorm v2 mysql driver does not auto-append parseTime/charset the way
		// the legacy jinzhu/gorm dialect did; without parseTime time columns are
		// returned as raw bytes. Match the legacy behavior explicitly.
		if !strings.Contains(strings.ToLower(dsn), "parsetime") {
			sep := "?"
			if strings.Contains(dsn, "?") {
				sep = "&"
			}
			dsn += sep + "charset=utf8mb4&parseTime=true&loc=Local"
		}
		return mysql.Open(dsn)
	case "sqlite3":
		return sqlite.Open(dsn)
	default:
		slog.ErrorContext(ctx, "Unsupported database", "database", driver)
		os.Exit(1)
		return nil
	}
}

// SaveWithRetry persists a model, retrying on transient failures. It replaces
// the legacy v1 Save semantics (removed from the generics API): a zero-valued
// primary key inserts, a set primary key does a full-row update (writing
// zero-valued fields via Select("*")) and falls back to insert if the row does
// not exist. It accepts any model type by resolving its primary key from the
// gorm schema.
func SaveWithRetry(ctx context.Context, db *gorm.DB, i interface{}) error {
	ctx, span := XBVRTrace.Start(ctx, "models.SaveWithRetry")
	defer span.End()
	var err error
	err = retry.Do(
		func() error {
			stmt := &gorm.Statement{DB: db.Session(&gorm.Session{})}
			if err := stmt.Parse(i); err != nil {
				return err
			}
			if len(stmt.Schema.PrimaryFields) != 1 {
				return gorm.ErrInvalidData
			}
			pf := stmt.Schema.PrimaryFields[0]
			v := reflect.ValueOf(i).Elem().FieldByName(pf.Name)
			if !v.IsValid() {
				return gorm.ErrInvalidData
			}
			if v.IsZero() {
				return db.Create(i).Error
			}
			// Backtick-quote the primary column so reserved-word column names
			// (e.g. KV's "key") work on both MySQL and SQLite.
			updated := db.Model(i).Select("*").Where("`"+pf.DBName+"` = ?", v.Interface()).Updates(i)
			if updated.Error != nil {
				return updated.Error
			}
			if updated.RowsAffected == 0 {
				// The row is either absent (update matched nothing) or present but
				// unchanged. On MySQL the driver does not enable clientFoundRows,
				// so an unchanged UPDATE also reports RowsAffected == 0. Use an
				// upsert so "absent -> insert" works and "present but unchanged"
				// does not error on a duplicate primary key.
				return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(i).Error
			}
			return nil
		},
	)

	if err != nil {
		slog.ErrorContext(ctx, "Failed to save", "error", err)
		os.Exit(1)
	}

	return nil
}

// saveGeneric reimplements the legacy v1 Save semantics (removed from the
// generics API) for a model keyed by the numeric ID column: a zero ID inserts,
// a set ID does a full-row update (writing zero-valued fields via Select("*"))
// and falls back to insert if the row does not exist.
func saveGeneric[T any](ctx context.Context, db *gorm.DB, o *T, id uint) error {
	if id == 0 {
		return gorm.G[T](db).Create(ctx, o)
	}
	// Full-row update (writing zero-valued fields via Select("*")), falling back
	// to insert if the row is absent. Updates is applied through the addressable
	// *T pointer (db.Model(o)) rather than the generics Updates (which takes a
	// value) to keep model struct associations addressable.
	updated := db.Model(o).Select("*").Where("id = ?", id).Updates(o)
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected == 0 {
		// Row absent, or present-but-unchanged (MySQL counts a no-op update as
		// 0 rows without clientFoundRows). Upsert so both cases succeed.
		return gorm.G[T](db, clause.OnConflict{UpdateAll: true}).Create(ctx, o)
	}
	return nil
}

// GetDB returns the shared, pooled database handle. The connection is opened
// lazily exactly once and reused for the lifetime of the process; callers
// must NOT close it. (Previously every call opened a fresh connection and
// handlers closed it per request, which serialised player-polling workloads
// on connection setup.)
func GetDB(ctx context.Context) (*gorm.DB, error) {
	ctx, span := XBVRTrace.Start(ctx, "models.GetDB")
	defer span.End()
	return GetCommonDB(ctx)
}

func GetCommonDB(ctx context.Context) (*gorm.DB, error) {
	ctx, span := XBVRTrace.Start(ctx, "models.GetCommonDB")
	defer span.End()
	if common.EnvConfig.DebugSQL {
		slog.DebugContext(ctx, "Getting Common DB handle", "caller", common.GetCallerFunctionName(ctx))
	}

	// Mutex-guarded lazy open that only caches on success — a transient
	// startup failure (e.g. MySQL not ready yet) is retried on the next call
	// instead of being cached forever.
	commonConnMu.Lock()
	defer commonConnMu.Unlock()

	if commonConnection != nil {
		return commonConnection, nil
	}

	err := retry.Do(
		func() error {
			dialector := newDialector(ctx, dbConn.Driver, dbConn.DSN)
			conn, err := gorm.Open(dialector, &gorm.Config{
				Logger: gormSlogLogger{},
			})
			if err != nil {
				return err
			}
			sqlDB, err := conn.DB()
			if err != nil {
				return err
			}
			sqlDB.SetConnMaxIdleTime(4 * time.Minute)
			if common.DBConnectionPoolSize > 0 {
				sqlDB.SetMaxOpenConns(common.DBConnectionPoolSize)
			}
			commonConnection = conn
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	return commonConnection, nil
}

// SetCommonDBForTests swaps the shared database handle and returns a function
// that restores the previous one. Test-only seam so handler tests can run
// against a seeded in-memory database instead of the real application DB.
func SetCommonDBForTests(ctx context.Context, db *gorm.DB) func() {
	ctx, span := XBVRTrace.Start(ctx, "models.SetCommonDBForTests")
	defer span.End()
	commonConnMu.Lock()
	prev := commonConnection
	commonConnection = db
	commonConnMu.Unlock()
	return func() {
		commonConnMu.Lock()
		commonConnection = prev
		commonConnMu.Unlock()
	}
}

// Lock functions

func CreateLock(ctx context.Context, lock string) {
	ctx, span := XBVRTrace.Start(ctx, "models.CreateLock")
	defer span.End()
	obj := KV{Key: "lock-" + lock, Value: "1"}
	obj.Save(ctx)

	common.PublishWS(ctx, "lock.change", map[string]interface{}{"name": lock, "locked": true})
}

func CheckLock(ctx context.Context, lock string) bool {
	ctx, span := XBVRTrace.Start(ctx, "models.CheckLock")
	defer span.End()
	db, _ := GetDB(ctx)

	var obj KV
	err := db.Where(&KV{Key: "lock-" + lock}).First(&obj).Error

	return err == nil
}

func RemoveLock(ctx context.Context, lock string) {
	ctx, span := XBVRTrace.Start(ctx, "models.RemoveLock")
	defer span.End()
	db, _ := GetDB(ctx)

	var obj KV
	db.Where(&KV{Key: "lock-" + lock}).Delete(&obj)

	common.PublishWS(ctx, "lock.change", map[string]interface{}{"name": lock, "locked": false})
}

func RemoveAllLocks(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "models.RemoveAllLocks")
	defer span.End()
	db, _ := GetDB(ctx)

	var locks []KV
	err := db.Where("`key` like 'lock-%'").Find(&locks).Error
	if err != nil {
		return
	}

	for _, lock := range locks {
		lockName := strings.Replace(lock.Key, "lock-", "", 1)
		RemoveLock(ctx, lockName)
	}
}

// gormSlogLogger routes gorm's internal logging through slog instead of
// gorm's default stdout logger. SQL traces (produced when DebugSQL enables
// the log) are emitted at Info so DEBUG_SQL works independently of the DEBUG
// flag — the same convention as the HTTP request log middleware; gorm's
// error entries map to Error. SQL traces are high-volume, so they carry
// common.SkipWampAttr to stay off the WAMP service.log topic.
type gormSlogLogger struct{}

func (gormSlogLogger) LogMode(gormlogger.LogLevel) gormlogger.Interface { return gormSlogLogger{} }

func (gormSlogLogger) Info(ctx context.Context, msg string, data ...interface{}) {
	slog.InfoContext(ctx, "gorm "+msg, data...)
}

func (gormSlogLogger) Warn(ctx context.Context, msg string, data ...interface{}) {
	slog.WarnContext(ctx, "gorm "+msg, data...)
}

func (gormSlogLogger) Error(ctx context.Context, msg string, data ...interface{}) {
	slog.ErrorContext(ctx, "gorm "+msg, data...)
}

func (gormSlogLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if err != nil {
		sql, _ := fc()
		slog.ErrorContext(ctx, "gorm error", "elapsed", time.Since(begin).String(), "sql", sql, "source", "gorm")
		return
	}
	if common.EnvConfig.DebugSQL {
		sql, rows := fc()
		slog.InfoContext(ctx, "gorm sql", "elapsed", time.Since(begin).String(), "rows", rows, "sql", sql, "source", "gorm", common.SkipWampAttr, true)
	}
}

func init() {
	common.InitPaths()
	common.InitLogging(context.Background())
	parseDBConnString(context.Background())
	GetCommonDB(context.Background())
}
