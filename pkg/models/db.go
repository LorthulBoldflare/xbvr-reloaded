package models

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/avast/retry-go/v4"
	"github.com/jinzhu/gorm"
	_ "github.com/jinzhu/gorm/dialects/mysql"
	_ "github.com/jinzhu/gorm/dialects/sqlite"
	_ "github.com/mattn/go-sqlite3"
	"github.com/thoas/go-funk"
	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xo/dburl"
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
	_, ok := gorm.GetDialect(dbConn.Driver)
	if !ok || !funk.Contains(supportedDB, dbConn.Driver) {
		slog.ErrorContext(ctx, "Unsupported database", "database", dbConn.Short())
		os.Exit(1)
	}
}

func GetDBConn(ctx context.Context) *dburl.URL {
	ctx, span := XBVRTrace.Start(ctx, "models.GetDBConn")
	defer span.End()
	return dbConn
}

func SaveWithRetry(ctx context.Context, db *gorm.DB, i interface{}) error {
	ctx, span := XBVRTrace.Start(ctx, "models.SaveWithRetry")
	defer span.End()
	var err error
	err = retry.Do(
		func() error {
			err = db.Save(i).Error
			if err != nil {
				return err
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
			conn, err := gorm.Open(dbConn.Driver, dbConn.DSN)
			if err != nil {
				return err
			}
			conn.LogMode(common.EnvConfig.DebugSQL)
			conn.DB().SetConnMaxIdleTime(4 * time.Minute)
			if common.DBConnectionPoolSize > 0 {
				conn.DB().SetMaxOpenConns(common.DBConnectionPoolSize)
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

func init() {
	common.InitPaths()
	common.InitLogging(context.Background())
	parseDBConnString(context.Background())
	GetCommonDB(context.Background())
}
