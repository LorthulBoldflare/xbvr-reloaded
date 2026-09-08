//go:build !legacy_ui

package ui

import (
	"embed"
	"net/http"
)

var Assets embed.FS

func GetFileSystem(useOS bool) http.FileSystem {
	return http.FS(Assets)
}
