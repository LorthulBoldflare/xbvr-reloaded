package api

import (
	"context"

	"github.com/emicklei/go-restful/v3"
)

func APIError(ctx context.Context, req *restful.Request, resp *restful.Response, status int, err error) {
	resp.WriteError(status, err)
}
