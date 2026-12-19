package api

import (
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/xbapps/xbvr/pkg/backup"
	"github.com/xbapps/xbvr/pkg/config"
	. "github.com/xbapps/xbvr/pkg/otel"
)

// BackupResource exposes the automatically-created pre-migration database
// backups so they can be listed and cleaned up over time.
type BackupResource struct{}

// backupNameParam sanitises a path parameter; only bare filenames are valid.
func validBackupName(p string) bool {
	return filepath.Base(p) == p
}

func (i BackupResource) RegisterRoutes(g *gin.RouterGroup) {
	r := RR{g}
	r.GET("", i.listBackups)
	r.POST("", i.createBackup)
	r.DELETE("/:name", i.deleteBackup)
}

func (i BackupResource) listBackups(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.listBackups")
	defer span.End()
	backups, err := backup.List(ctx)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, backups)
}

func (i BackupResource) createBackup(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.createBackup")
	defer span.End()
	info, err := backup.Create(ctx)
	if err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	if _, err := backup.Cleanup(ctx, config.Config.Advanced.BackupRetentionDays); err != nil {
		slog.WarnContext(ctx, "Failed to clean up old database backups", "error", err)
	}
	c.JSON(http.StatusOK, info)
}

func (i BackupResource) deleteBackup(c *gin.Context) {
	ctx := c.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.deleteBackup")
	defer span.End()
	name := c.Param("name")
	if !validBackupName(name) {
		APIError(c, http.StatusBadRequest, errors.New("invalid backup name"))
		return
	}
	if err := backup.Delete(ctx, name); err != nil {
		APIError(c, http.StatusInternalServerError, err)
		return
	}
	c.Status(http.StatusOK)
}
