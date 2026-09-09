package tasks

import . "github.com/xbapps/xbvr/pkg/otel"

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net"
	"path/filepath"
	"time"

	"github.com/nfnt/resize"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/dms/dlna/dms"
	"github.com/xbapps/xbvr/ui"
	"go.opentelemetry.io/otel/codes"
)

type dmsConfig struct {
	Path                string
	IfName              string
	Http                string
	FriendlyName        string
	LogHeaders          bool
	NoTranscode         bool
	NoProbe             bool
	StallEventSubscribe bool
	NotifyInterval      time.Duration
	IgnoreHidden        bool
	IgnoreUnreadable    bool
}

var dmsServer *dms.Server
var dmsStarted bool

func initDMS(ctx context.Context) (retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.initDMS")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	var dmsConfig = &dmsConfig{
		Path:           "",
		IfName:         "",
		Http:           ":1338",
		FriendlyName:   "",
		LogHeaders:     false,
		NotifyInterval: 30 * time.Second,
	}

	httpConn, err := net.Listen("tcp", dmsConfig.Http)
	if err != nil {
		return err
	}

	dmsServer = &dms.Server{
		Interfaces: func(ifName string) (ifs []net.Interface) {
			var err error
			if ifName == "" {
				ifs, err = net.Interfaces()
			} else {
				var if_ *net.Interface
				if_, err = net.InterfaceByName(ifName)
				if if_ != nil {
					ifs = append(ifs, *if_)
				}
			}
			if err != nil {
				slog.ErrorContext(ctx, "Error listing interfaces", "error", err)
			}
			var tmp []net.Interface
			for _, if_ := range ifs {
				if if_.Flags&net.FlagUp == 0 || if_.MTU <= 0 {
					continue
				}
				tmp = append(tmp, if_)
			}
			ifs = tmp
			return
		}(dmsConfig.IfName),
		HTTPConn:       httpConn,
		FriendlyName:   dmsConfig.FriendlyName,
		RootObjectPath: filepath.Clean(dmsConfig.Path),
		LogHeaders:     dmsConfig.LogHeaders,
		NoTranscode:    dmsConfig.NoTranscode,
		NoProbe:        dmsConfig.NoProbe,
		Icons: []dms.Icon{
			{
				Width:      48,
				Height:     48,
				Depth:      8,
				Mimetype:   "image/png",
				ReadSeeker: readIcon(ctx, config.Config.Interfaces.DLNA.ServiceImage, 48),
			},
			{
				Width:      128,
				Height:     128,
				Depth:      8,
				Mimetype:   "image/png",
				ReadSeeker: readIcon(ctx, config.Config.Interfaces.DLNA.ServiceImage, 128),
			},
		},
		StallEventSubscribe: dmsConfig.StallEventSubscribe,
		NotifyInterval:      dmsConfig.NotifyInterval,
		IgnoreHidden:        dmsConfig.IgnoreHidden,
		IgnoreUnreadable:    dmsConfig.IgnoreUnreadable,
	}
	return nil
}

func getIconReader(ctx context.Context, fn string) (ret1 io.Reader, retErr error) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.getIconReader")
	defer span.End()
	defer func() {
		if retErr != nil {
			span.RecordError(retErr)
			span.SetStatus(codes.Error, "error")
		}
	}()
	b, err := ui.Assets.ReadFile("dist/dlna/" + fn + ".png")
	return bytes.NewReader(b), err
}

func readIcon(ctx context.Context, path string, size uint) *bytes.Reader {
	ctx, span := XBVRTrace.Start(ctx, "tasks.readIcon")
	defer span.End()
	r, err := getIconReader(ctx, path)
	if err != nil {
		slog.ErrorContext(ctx, "Cannot read DLNA icon", "path", path, "error", err)
		return bytes.NewReader(nil)
	}
	imageData, _, err := image.Decode(r)
	if err != nil {
		slog.ErrorContext(ctx, "Cannot decode DLNA icon", "path", path, "error", err)
		return bytes.NewReader(nil)
	}
	return resizeImage(ctx, imageData, size)
}

func resizeImage(ctx context.Context, imageData image.Image, size uint) *bytes.Reader {
	ctx, span := XBVRTrace.Start(ctx, "tasks.resizeImage")
	defer span.End()
	img := resize.Resize(size, size, imageData, resize.Lanczos3)
	var buff bytes.Buffer
	png.Encode(&buff, img)
	return bytes.NewReader(buff.Bytes())
}

func StartDMS(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StartDMS")
	defer span.End()
	if err := initDMS(ctx); err != nil {
		slog.ErrorContext(ctx, "DLNA server not started", "error", err)
		return
	}
	go func() {
		slog.InfoContext(ctx, "Starting DLNA")
		if err := dmsServer.Serve(ctx); err != nil {
			slog.ErrorContext(ctx, "DLNA server stopped with error", "error", err)
		}
	}()
	dmsStarted = true
}

func StopDMS(ctx context.Context) {
	ctx, span := XBVRTrace.Start(ctx, "tasks.StopDMS")
	defer span.End()
	slog.InfoContext(ctx, "Stopping DLNA")
	err := dmsServer.Close(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "Error stopping DLNA server", "error", err)
	}
	dmsStarted = false
}

func IsDMSStarted(ctx context.Context) bool {
	ctx, span := XBVRTrace.Start(ctx, "tasks.IsDMSStarted")
	defer span.End()
	return dmsStarted
}
