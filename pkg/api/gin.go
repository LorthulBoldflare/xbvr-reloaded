package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	. "github.com/xbapps/xbvr/pkg/otel"
)

// APIError writes the error message as a plain-text body with the given
// status. This matches the previous go-restful stack's WriteError wire format
// (both UIs read error responses with res.text()).
func APIError(c *gin.Context, status int, err error) {
	_, span := XBVRTrace.Start(c.Request.Context(), "api.APIError")
	defer span.End()
	span.RecordError(err)
	c.String(status, err.Error())
}

// RR registers routes on a gin.RouterGroup with the trailing-slash tolerance
// the previous go-restful stack provided: every route is registered in both
// its plain and its trailing-slash form, so /x and /x/ are both served
// directly with no client-visible redirect (production behaviour).
//
// Catch-all routes (containing "*") are exempt: gin panics when a catch-all's
// parent node would gain a "/" child, and a catch-all already matches the
// trailing-slash form of its parent anyway.
type RR struct{ G *gin.RouterGroup }

func (r RR) H(method, p string, h ...gin.HandlerFunc) {
	r.G.Handle(method, p, h...)
	if p == "" {
		r.G.Handle(method, "/", h...)
		return
	}
	if !strings.Contains(p, "*") {
		r.G.Handle(method, p+"/", h...)
	}
}

func (r RR) GET(p string, h ...gin.HandlerFunc)    { r.H(http.MethodGet, p, h...) }
func (r RR) POST(p string, h ...gin.HandlerFunc)   { r.H(http.MethodPost, p, h...) }
func (r RR) PUT(p string, h ...gin.HandlerFunc)    { r.H(http.MethodPut, p, h...) }
func (r RR) DELETE(p string, h ...gin.HandlerFunc) { r.H(http.MethodDelete, p, h...) }
func (r RR) HEAD(p string, h ...gin.HandlerFunc)   { r.H(http.MethodHead, p, h...) }
