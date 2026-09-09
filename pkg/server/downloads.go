package server

import (
	"net/http"

	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
)

type DownloadHandler struct {
}

func (h DownloadHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.DownloadHandler.ServeHTTP")
	defer span.End()
	serveFileFromDir(ctx, w, r, common.DownloadDir, true)
}
