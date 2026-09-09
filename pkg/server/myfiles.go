package server

import (
	"net/http"

	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
)

type MyFilesHandler struct {
}

func (h MyFilesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.MyFilesHandler.ServeHTTP")
	defer span.End()
	serveFileFromDir(ctx, w, r, common.MyFilesDir, false)
}
