package server

import (
	"context"
	"net/http"

	"github.com/fcjr/aia-transport-go"
	"github.com/xbapps/xbvr/pkg/common"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
)

// Change INCOMING response header's Cache-Control for persistent disk cache
type ForceCacheTransport struct {
	Transport http.RoundTripper
}

// RoundTrip transport function that will force a Cache-Control of 5 years
// on all HTTP 2xx responses, so that httpcache used by imageproxy will continue
// to handle the cache as fresh, even when no cache header is set by upstream
// server.
func (s *ForceCacheTransport) RoundTrip(r *http.Request) (ret1 *http.Response, retErr error) {
	ctx := r.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.ForceCacheTransport.RoundTrip")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	// Perform original request
	resp, err := s.Transport.RoundTrip(r)
	if err != nil {
		return nil, err
	}

	// Overwrite cache behavior on 2xx responses
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Force cache duration in the diskCache to 5 years
		resp.Header.Set("Cache-Control", "public, max-age=157680000")
	}

	return resp, nil
}

func NewForceCacheTransport(skipBlocklist bool) *ForceCacheTransport {
	fct := new(ForceCacheTransport)

	if skipBlocklist {
		// Used in testing. Sometimes we need to disable SSRF protection there.
		fct.Transport = http.DefaultTransport
	} else {
		// this is what willnorris.com/go/imageproxy does by default,
		// so keep the same here. SSRFSafeTransport re-validates every fetch —
		// including redirect hops — so a proxied image URL cannot rebound or
		// redirect to a denied internal address.
		base, _ := aia.NewTransport()
		fct.Transport = common.SSRFSafeTransport{Base: base}
	}

	return fct
}

// Change OUTGOING response header cache control, so that VR client
// will not cache as long as we do. This helps refresh the data in the
// VR client after a user has wiped the disk cache in xbvr.
type CacheHeaderResponseWriter struct {
	http.ResponseWriter
}

func (w *CacheHeaderResponseWriter) WriteHeader(statusCode int) {
	if statusCode >= 200 && statusCode < 300 {
		// Force cache duration for VR client to 1 day
		w.Header().Set("Cache-Control", "public, max-age=86400")
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func ForceShortCacheHandler(ctx context.Context, next http.Handler) http.Handler {
	ctx, span := XBVRTrace.Start(ctx, "server.ForceShortCacheHandler")
	defer span.End()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&CacheHeaderResponseWriter{w}, r)
	})
}
