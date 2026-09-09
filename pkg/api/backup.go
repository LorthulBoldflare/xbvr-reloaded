package api

import (
	"errors"
	"net/http"
	"path/filepath"

	restfulspec "github.com/emicklei/go-restful-openapi/v2"
	"github.com/emicklei/go-restful/v3"

	"github.com/xbapps/xbvr/pkg/backup"
	. "github.com/xbapps/xbvr/pkg/otel"
)

// BackupResource exposes the automatically-created pre-migration database
// backups so they can be listed and cleaned up over time.
type BackupResource struct{}

// backupNameParam sanitises a path parameter; only bare filenames are valid.
func validBackupName(p string) bool {
	return filepath.Base(p) == p
}

func (i BackupResource) WebService() *restful.WebService {
	tags := []string{"Backup"}

	ws := new(restful.WebService)

	ws.Path("/api/backup").
		Produces(restful.MIME_JSON)

	ws.Route(ws.GET("").To(i.listBackups).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes([]backup.BackupInfo{}))

	ws.Route(ws.POST("").To(i.createBackup).
		Metadata(restfulspec.KeyOpenAPITags, tags).
		Writes(backup.BackupInfo{}))

	ws.Route(ws.DELETE("/{name}").To(i.deleteBackup).
		Param(ws.PathParameter("name", "Backup filename")).
		Metadata(restfulspec.KeyOpenAPITags, tags))

	return ws
}

func (i BackupResource) listBackups(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.listBackups")
	defer span.End()
	backups, err := backup.List(ctx)
	if err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}
	resp.WriteHeaderAndEntity(http.StatusOK, backups)
}

func (i BackupResource) createBackup(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.createBackup")
	defer span.End()
	info, err := backup.Create(ctx)
	if err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}
	resp.WriteHeaderAndEntity(http.StatusOK, info)
}

func (i BackupResource) deleteBackup(req *restful.Request, resp *restful.Response) {
	ctx := req.Request.Context()
	ctx, span := XBVRTrace.Start(ctx, "api.BackupResource.deleteBackup")
	defer span.End()
	name := req.PathParameter("name")
	if !validBackupName(name) {
		resp.WriteError(http.StatusBadRequest, errors.New("invalid backup name"))
		return
	}
	if err := backup.Delete(ctx, name); err != nil {
		APIError(ctx, req, resp, http.StatusInternalServerError, err)
		return
	}
	resp.WriteHeader(http.StatusOK)
}
