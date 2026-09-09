package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/disintegration/imaging"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/models"
	. "github.com/xbapps/xbvr/pkg/otel"
	"go.opentelemetry.io/otel/codes"
	"golang.org/x/sync/singleflight"
	"willnorris.com/go/imageproxy"
)

const thumbnailWidth = 700
const thumbnailHeight = 420
const heatmapHeight = 10
const heatmapMargin = 3
const maximumHeatmaps = 20 // maximumHeatmaps*(heatmapHeight+heatmapMargin) needs to be lower than thumbnailHeight

type BufferResponseWriter struct {
	header     http.Header
	statusCode int
	buf        *bytes.Buffer
}

func (myrw *BufferResponseWriter) Write(p []byte) (int, error) {
	return myrw.buf.Write(p)
}

func (w *BufferResponseWriter) Header() http.Header {
	return w.header
}

func (w *BufferResponseWriter) WriteHeader(statusCode int) {
	w.statusCode = statusCode
}

type HeatmapThumbnailProxy struct {
	ImageProxy *imageproxy.Proxy
	Cache      imageproxy.Cache
	sfGroup    singleflight.Group
}

func NewHeatmapThumbnailProxy(imageproxy *imageproxy.Proxy, cache imageproxy.Cache) *HeatmapThumbnailProxy {
	proxy := &HeatmapThumbnailProxy{
		ImageProxy: imageproxy,
		Cache:      cache,
	}
	return proxy
}

func getScriptFiles(ctx context.Context, urlpart string) (ret1 []models.File, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "server.getScriptFiles")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	sceneId, err := strconv.Atoi(urlpart)
	files := make([]models.File, 0)
	if err != nil {
		return files, err
	}

	var scene models.Scene
	err = scene.GetIfExistByPK(ctx, uint(sceneId))
	if err != nil {
		return files, err
	}

	scriptfiles, err := scene.GetScriptFilesSorted(ctx, config.Config.Interfaces.Players.ScriptSortSeq)
	if err != nil || len(scriptfiles) < 1 {
		return files, fmt.Errorf("scene %d has no script files", sceneId)
	}

	files = append(files, scriptfiles...)

	return files, nil
}

func getHeatmapImageForScene(ctx context.Context, fileId uint) (ret1 image.Image, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "server.getHeatmapImageForScene")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	heatmapFilename := filepath.Join(common.ScriptHeatmapDir, fmt.Sprintf("heatmap-%d.png", fileId))
	heatmapFile, err := os.Open(heatmapFilename)
	if err != nil {
		return nil, err
	}

	heatmapImage, err := png.Decode(heatmapFile)
	heatmapFile.Close()
	if err != nil {
		return nil, err
	}

	return heatmapImage, nil
}

func createHeatmapThumbnail(ctx context.Context, out *bytes.Buffer, r io.Reader, heatmapImages []image.Image) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "server.createHeatmapThumbnail")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	thumbnailImage, err := jpeg.Decode(r)

	if err != nil {
		return err
	}

	heatmapsHeight := len(heatmapImages) * (heatmapHeight + heatmapMargin)
	rect := thumbnailImage.Bounds()
	if rect.Dx() != thumbnailWidth || rect.Dy() != thumbnailHeight-heatmapsHeight {
		thumbnailImage = imaging.Fill(thumbnailImage, thumbnailWidth, thumbnailHeight-heatmapsHeight, imaging.Center, imaging.Linear)
	}

	canvas := image.NewNRGBA(image.Rect(0, 0, thumbnailWidth, thumbnailHeight))

	drawRect := image.Rect(0, 0, thumbnailWidth, thumbnailHeight-heatmapsHeight)
	draw.Draw(canvas, drawRect, thumbnailImage, image.Point{}, draw.Over)

	for i := range heatmapImages {
		heatmapImage := imaging.Resize(heatmapImages[i], thumbnailWidth, heatmapHeight, imaging.Linear)

		drawRect = image.Rect(0, thumbnailHeight-heatmapsHeight+heatmapMargin+i*(heatmapHeight+heatmapMargin), thumbnailWidth, thumbnailHeight)
		draw.Draw(canvas, drawRect, heatmapImage, image.Point{}, draw.Over)
	}

	jpeg.Encode(out, canvas, &jpeg.Options{Quality: 90})
	return nil
}

func (p *HeatmapThumbnailProxy) serveImageproxyResponse(w http.ResponseWriter, r *http.Request, imageURL string) {
	ctx := r.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.HeatmapThumbnailProxy.serveImageproxyResponse")
	defer span.End()
	proxyURL := "/700x/" + imageURL
	r2 := new(http.Request)
	*r2 = *r
	r2.URL = new(url.URL)
	*r2.URL = *r.URL
	r2.URL.Path = proxyURL
	p.ImageProxy.ServeHTTP(w, r2)
}

func (p *HeatmapThumbnailProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ctx, span := XBVRTrace.Start(ctx, "server.HeatmapThumbnailProxy.ServeHTTP")
	defer span.End()

	parts := strings.SplitN(r.URL.Path, "/", 3)
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}

	imageURL := parts[2]
	files, err := getScriptFiles(ctx, parts[1])
	if err != nil {
		p.serveImageproxyResponse(w, r, imageURL)
		return
	}

	loadFromCache := true

	for i := range files {
		if files[i].RefreshHeatmapCache {
			loadFromCache = false
			break
		}
	}

	// Hash the image URL so cache keys have a bounded, filesystem-safe length
	// regardless of the (unbounded) length of the original URL.
	cacheKey := fmt.Sprintf("%d:%x", files[0].ID, sha256.Sum256([]byte(imageURL)))

	if loadFromCache {
		cachedContent, ok := p.Cache.Get(cacheKey)
		if ok {
			w.Header().Add("Content-Type", "image/jpeg")
			w.Header().Add("Content-Length", fmt.Sprint(len(cachedContent)))
			if _, err := io.Copy(w, bytes.NewReader(cachedContent)); err != nil {
				slog.WarnContext(ctx, "Failed to send out response", "error", err)
			}
			return
		}
	}

	// Coalesce concurrent cache misses for the same key so only one request
	// renders the thumbnail (and hits the upstream image) at a time.
	v, err, _ := p.sfGroup.Do(cacheKey, func() (interface{}, error) {
		return p.renderHeatmapThumbnail(ctx, r, cacheKey, files, imageURL, loadFromCache)
	})
	if err == errNoHeatmaps {
		p.serveImageproxyResponse(w, r, imageURL)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "Failed to render heatmap thumbnail", "error", err)
		p.serveImageproxyResponse(w, r, imageURL)
		return
	}

	content := v.([]byte)
	w.Header().Add("Content-Type", "image/jpeg")
	w.Header().Add("Content-Length", fmt.Sprint(len(content)))
	if _, err := io.Copy(w, bytes.NewReader(content)); err != nil {
		slog.WarnContext(ctx, "Failed to send out response", "error", err)
	}
}

var errNoHeatmaps = fmt.Errorf("no heatmaps available")

func (p *HeatmapThumbnailProxy) renderHeatmapThumbnail(ctx context.Context, r *http.Request, cacheKey string, files []models.File, imageURL string, loadFromCache bool) (ret1 []byte, retErr error) {
	ctx,
		// Re-check the cache: another flight may have rendered this key while we
		// were waiting for the singleflight slot.
		span := XBVRTrace.Start(ctx, "server.HeatmapThumbnailProxy.renderHeatmapThumbnail")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()

	if loadFromCache {
		if cachedContent, ok := p.Cache.Get(cacheKey); ok {
			return cachedContent, nil
		}
	}

	heatmapImages := make([]image.Image, 0)

	for i := range files {
		heatmapImage, err := getHeatmapImageForScene(ctx, files[i].ID)
		if err == nil {
			heatmapImages = append(heatmapImages, heatmapImage)
			if len(heatmapImages) == maximumHeatmaps {
				break
			}
		}
	}

	if len(heatmapImages) == 0 {
		return nil, errNoHeatmaps
	}

	for i := range files {
		file := files[i]
		file.RefreshHeatmapCache = false
		file.Save(ctx)
	}

	heatmapsHeight := len(heatmapImages) * (heatmapHeight + heatmapMargin)
	proxyURL := fmt.Sprintf("/%dx%d,jpeg/%s", thumbnailWidth, thumbnailHeight-heatmapsHeight, imageURL)
	r2 := new(http.Request)
	*r2 = *r
	r2.URL = new(url.URL)
	*r2.URL = *r.URL
	r2.URL.Path = proxyURL
	imageproxyResponseWriter := &BufferResponseWriter{
		header: http.Header{},
		buf:    &bytes.Buffer{},
	}
	p.ImageProxy.ServeHTTP(imageproxyResponseWriter, r2)

	respbody, err := io.ReadAll(imageproxyResponseWriter.buf)
	if err != nil {
		return respbody, nil
	}

	var output bytes.Buffer
	if err := createHeatmapThumbnail(ctx, &output, bytes.NewReader(respbody), heatmapImages); err != nil {
		// thumbnail composition failed; serve the original proxied image
		return respbody, nil
	}

	p.Cache.Set(cacheKey, output.Bytes())
	return output.Bytes(), nil
}
