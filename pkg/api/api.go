package api

import (
	"context"

	"github.com/emicklei/go-restful/v3"
	. "github.com/xbapps/xbvr/pkg/otel"
)

func APIError(ctx context.Context, req *restful.Request, resp *restful.Response, status int, err error) {
	ctx, span := XBVRTrace.Start(ctx, "api.APIError")
	defer span.End()
	resp.WriteError(status, err)
}
