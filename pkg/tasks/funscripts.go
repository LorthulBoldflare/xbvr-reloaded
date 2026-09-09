package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"

	"github.com/xbapps/xbvr/pkg/models"
	"go.opentelemetry.io/otel/codes"
	"gorm.io/gorm"
)

func ExportFunscripts(ctx context.Context, w http.ResponseWriter, updatedOnly bool) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.ExportFunscripts")
	defer span.End()

	w.Header().Set("Content-Type", "application/zip")
	if updatedOnly {
		w.Header().Set("Content-Disposition", "attachment; filename=\"funscripts-update.zip\"")
	} else {
		w.Header().Set("Content-Disposition", "attachment; filename=\"funscripts.zip\"")
	}

	zipWriter := zip.NewWriter(w)
	defer zipWriter.Close()

	db, _ := models.GetDB(ctx)

	var scenes []models.Scene
	scenes, _ = gorm.G[models.Scene](db).Where("is_scripted = ?", true).Order("scene_id").Find(ctx)

	for _, scene := range scenes {
		scriptFiles, err := scene.GetScriptFiles(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "Error getting script files", "error", err)
			return
		}

		for i, file := range scriptFiles {
			if i == 0 {
				if file.Exists(ctx) {
					if !file.IsExported || !updatedOnly {
						funscriptName := fmt.Sprintf("%s.funscript", scene.GetFunscriptTitle(ctx))

						if err = AddFileToZip(ctx, zipWriter, file.GetPath(ctx), funscriptName); err != nil {
							slog.ErrorContext(ctx, "Error when adding file to zip", "error", err, "file", funscriptName)
							continue
						}
					}

					if !file.IsExported {
						file.IsExported = true
						file.Save(ctx)
					}
				}
			} else {
				if file.IsExported {
					file.IsExported = false
					file.Save(ctx)
				}
			}
		}
	}
}

func AddFileToZip(ctx context.Context, zipWriter *zip.Writer, srcfilename, zipfilename string) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.AddFileToZip")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	fileToZip, err := os.Open(srcfilename)
	if err != nil {
		return err
	}
	defer fileToZip.Close()

	// Get the file information
	info, err := fileToZip.Stat()
	if err != nil {
		return err
	}

	header, err := zip.FileInfoHeader(info)
	if err != nil {
		return err
	}

	// Using FileInfoHeader() above only uses the basename of the file. If we want
	// to preserve the folder structure we can overwrite this with the full path.
	header.Name = zipfilename

	// Change to deflate to gain better compression
	// see http://golang.org/pkg/archive/zip/#pkg-constants
	header.Method = zip.Deflate

	writer, err := zipWriter.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(writer, fileToZip)
	return err
}
