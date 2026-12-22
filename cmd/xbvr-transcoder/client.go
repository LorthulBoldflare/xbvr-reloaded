package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
)

var (
	errCancel        = errors.New("job cancelled by xbvr")
	errUnknownJob    = errors.New("unknown job")
	errNotOwner      = errors.New("job belongs to another client")
	errPreviewStored = errors.New("preview already stored")
	errServer        = errors.New("xbvr could not store the preview")
	errTransient     = errors.New("xbvr API temporarily unavailable")
)

type apiClient struct {
	base          string
	token         string
	clientID      string
	version       string
	ffmpegPath    string
	ffmpegVersion string
	http          http.Client
	// callTimeout bounds an ordinary API call (claim, progress, complete,
	// fail) so a hung connection cannot stall the outage grace timer forever.
	// Preview uploads are excluded because they carry a large multipart body.
	callTimeout time.Duration
}

// withCallTimeout applies callTimeout to ctx unless it is zero.
func (c *apiClient) withCallTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.callTimeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, c.callTimeout)
}

// progressState is per job. Workers share one apiClient, so progress cannot
// live on it. The identity fields are immutable per job and let a restarted
// server recognize an in-flight preview from its progress heartbeat.
type progressState struct {
	mu              sync.Mutex
	outSeconds      float64
	duration        float64
	speed           string
	kind            string
	sceneID         string
	previewFilename string
}

func (p *progressState) note(outSec, duration float64, speed string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if outSec >= 0 {
		p.outSeconds = outSec
	}
	if duration > 0 {
		p.duration = duration
	}
	if speed != "" {
		p.speed = speed
	}
}

func (p *progressState) snapshot() (outSec, duration float64, speed, kind, sceneID, previewFilename string) {
	if p == nil {
		return 0, 0, "", "", "", ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outSeconds, p.duration, p.speed, p.kind, p.sceneID, p.previewFilename
}

func (c *apiClient) claim(ctx context.Context) (transcode.Job, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.claim")
	defer span.End()
	ctx, cancelTimeout := c.withCallTimeout(ctx)
	defer cancelTimeout()
	body, _ := json.Marshal(transcode.Claim{
		ClientID:      c.clientID,
		Version:       c.version,
		FFmpegVersion: c.ffmpegVersion,
		FFmpegPath:    c.ffmpegPath,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/claim", "application/json", bytes.NewReader(body))
	if err != nil {
		return transcode.Job{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return transcode.Job{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return transcode.Job{}, false, statusErr(resp)
	}
	var job transcode.Job
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		return transcode.Job{}, false, err
	}
	return job, true, nil
}

// sceneFile asks XBVR for the source file path a transcode job for sceneID
// would be given. Used by -test-scene to verify path mapping and file access.
func (c *apiClient) sceneFile(ctx context.Context, sceneID string) (transcode.SceneFile, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.sceneFile")
	defer span.End()
	ctx, cancelTimeout := c.withCallTimeout(ctx)
	defer cancelTimeout()
	resp, err := c.do(ctx, http.MethodGet,
		"/api/transcoder/scene/"+url.PathEscape(sceneID)+"/file", "", nil)
	if err != nil {
		return transcode.SceneFile{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return transcode.SceneFile{}, statusErr(resp)
	}
	var f transcode.SceneFile
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return transcode.SceneFile{}, err
	}
	return f, nil
}

func (c *apiClient) progress(ctx context.Context, id string, p *progressState) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.progress")
	defer span.End()
	ctx, cancelTimeout := c.withCallTimeout(ctx)
	defer cancelTimeout()
	out, dur, speed, kind, sceneID, previewFilename := p.snapshot()
	body, _ := json.Marshal(transcode.Progress{
		ClientID:        c.clientID,
		OutSeconds:      out,
		Duration:        dur,
		Speed:           speed,
		Kind:            kind,
		SceneID:         sceneID,
		PreviewFilename: previewFilename,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/jobs/"+id+"/progress", "application/json", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	return readCancel(resp)
}

func (c *apiClient) complete(ctx context.Context, id, outputPath string) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.complete")
	defer span.End()
	ctx, cancelTimeout := c.withCallTimeout(ctx)
	defer cancelTimeout()
	body, _ := json.Marshal(transcode.Complete{
		ClientID:   c.clientID,
		OutputPath: outputPath,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/jobs/"+id+"/complete", "application/json", bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	cancel, err := readCancel(resp)
	if err != nil {
		return false, err
	}
	if cancel {
		return true, errCancel
	}
	return false, nil
}

func (c *apiClient) fail(ctx context.Context, id, message string) error {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.fail")
	defer span.End()
	ctx, cancelTimeout := c.withCallTimeout(ctx)
	defer cancelTimeout()
	body, _ := json.Marshal(transcode.Fail{
		ClientID: c.clientID,
		Error:    message,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/jobs/"+id+"/fail", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNotFound, http.StatusForbidden:
		// 404/403 mean there is nothing left to report on this job.
		return nil
	}
	return statusErr(resp)
}

func (c *apiClient) uploadPreview(ctx context.Context, id string, job transcode.Job, path string) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.uploadPreview")
	defer span.End()
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if err := w.WriteField("client_id", c.clientID); err != nil {
		return false, err
	}
	if err := w.WriteField("kind", job.Kind); err != nil {
		return false, err
	}
	if err := w.WriteField("scene_id", job.SceneID); err != nil {
		return false, err
	}
	if job.Preview != nil {
		if err := w.WriteField("preview_filename", job.Preview.Filename); err != nil {
			return false, err
		}
	}
	part, err := w.CreateFormFile("file", "preview.mp4")
	if err != nil {
		return false, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return false, err
	}
	if err := w.Close(); err != nil {
		return false, err
	}
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/jobs/"+id+"/preview", w.FormDataContentType(), &buf)
	if err != nil {
		return false, fmt.Errorf("%w: %v", errTransient, err)
	}
	if resp.StatusCode == http.StatusInternalServerError {
		resp.Body.Close()
		return false, errServer
	}
	cancel, err := readCancel(resp)
	if err != nil {
		return false, err
	}
	if cancel {
		return true, errCancel
	}
	return false, nil
}

func (c *apiClient) do(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Response, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.do")
	defer span.End()
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		resp.Body.Close()
		return nil, errors.New("transcoder token rejected")
	}
	return resp, nil
}

func readCancel(resp *http.Response) (bool, error) {
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return false, errUnknownJob
	case http.StatusForbidden:
		return false, errNotOwner
	case http.StatusConflict:
		return false, errPreviewStored
	case http.StatusOK:
		var r transcode.Cancel
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			return false, err
		}
		return r.Cancel, nil
	default:
		return false, fmt.Errorf("%w: %w", errTransient, statusErr(resp))
	}
}

func statusErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if len(b) == 0 {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	return fmt.Errorf("http %d: %s", resp.StatusCode, bytes.TrimSpace(b))
}
