package server

import (
	"context"
	. "github.com/xbapps/xbvr/pkg/otel"
	"net/http"
	"net/url"
	"strings"
)

// wsOriginAllowed reports whether a websocket upgrade request may proceed.
func wsOriginAllowed(ctx context.Context, req *http.Request) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.wsOriginAllowed")

	// browserOriginMatchesHost implements the same-origin rule shared by the
	// /ws/ proxy and the CSRF check in apiAuthFilter: requests carrying an
	// Origin header (i.e. initiated by a web page) must be same-origin with the
	// XBVR UI — the Origin host must equal the request Host. Requests without
	// an Origin header (non-browser clients) are allowed.
	defer span.End()
	return browserOriginMatchesHost(ctx, req)
}

func browserOriginMatchesHost(ctx context.Context, req *http.Request) bool {
	ctx, span := XBVRTrace.Start(ctx, "server.browserOriginMatchesHost")
	defer span.End()
	origin := req.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Host, req.Host)
}
