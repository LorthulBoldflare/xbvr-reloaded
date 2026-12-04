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
	"os"
	"sync"

	. "github.com/xbapps/xbvr/pkg/otel"
	"github.com/xbapps/xbvr/pkg/transcode"
)

var (
	errCancel     = errors.New("job cancelled by xbvr")
	errUnknownJob = errors.New("unknown job")
	errNotOwner   = errors.New("job belongs to another client")
	errServer     = errors.New("xbvr could not store the preview")
)

type apiClient struct {
	base          string
	token         string
	clientID      string
	version       string
	ffmpegPath    string
	ffmpegVersion string
	http          http.Client
}

// progressState is per job. Workers share one apiClient, so progress cannot
// live on it.
type progressState struct {
	mu         sync.Mutex
	outSeconds float64
	duration   float64
	speed      string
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

func (p *progressState) snapshot() (float64, float64, string) {
	if p == nil {
		return 0, 0, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.outSeconds, p.duration, p.speed
}

func (c *apiClient) claim(ctx context.Context) (transcode.Job, bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.claim")
	defer span.End()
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

func (c *apiClient) progress(ctx context.Context, id string, p *progressState) (bool, error) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.progress")
	defer span.End()
	out, dur, speed := p.snapshot()
	body, _ := json.Marshal(transcode.Progress{
		ClientID:   c.clientID,
		OutSeconds: out,
		Duration:   dur,
		Speed:      speed,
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

func (c *apiClient) fail(ctx context.Context, id, message string) {
	ctx, span := XBVRTrace.Start(ctx, "main.apiClient.fail")
	defer span.End()
	body, _ := json.Marshal(transcode.Fail{
		ClientID: c.clientID,
		Error:    message,
	})
	resp, err := c.do(ctx, http.MethodPost, "/api/transcoder/jobs/"+id+"/fail", "application/json", bytes.NewReader(body))
	if err != nil {
		return
	}
	resp.Body.Close()
}

func (c *apiClient) uploadPreview(ctx context.Context, id, path string) (bool, error) {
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
		return false, err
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
	case http.StatusOK:
		var r transcode.Cancel
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
			return false, err
		}
		return r.Cancel, nil
	default:
		return false, statusErr(resp)
	}
}

func statusErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if len(b) == 0 {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	return fmt.Errorf("http %d: %s", resp.StatusCode, bytes.TrimSpace(b))
}
