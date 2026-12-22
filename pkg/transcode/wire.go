package transcode

// Job is one unit of work handed to a transcoder. ID is a UUID minted when
// the job is claimed. A restarted API does not recognize it and cancels it.
type Job struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	SourcePath    string   `json:"source_path"`
	SceneID       string   `json:"scene_id"`
	FileID        uint     `json:"file_id,omitempty"`
	Target        string   `json:"target,omitempty"`
	Level         string   `json:"level,omitempty"`
	OutputPath    string   `json:"output_path,omitempty"`
	Projection    string   `json:"projection,omitempty"`
	PreserveAlpha bool     `json:"preserve_alpha"`
	Preview       *Preview `json:"preview,omitempty"`
}

// Preview is the preview recipe. These are library settings; the transcoder
// chooses the ffmpeg invocation and uploads the mp4.
type Preview struct {
	StartTime     int     `json:"start_time"`
	SnippetLength float64 `json:"snippet_length"`
	SnippetAmount int     `json:"snippet_amount"`
	Resolution    int     `json:"resolution"`
	ExtraSnippet  bool    `json:"extra_snippet"`
	Filename      string  `json:"filename"`
}

// Claim is the body of POST /api/transcoder/claim.
type Claim struct {
	ClientID      string `json:"client_id"`
	Version       string `json:"version"`
	FFmpegVersion string `json:"ffmpeg_version"`
	FFmpegPath    string `json:"ffmpeg_path"`
}

// Progress is a heartbeat. A post at least every 15 seconds keeps the lease.
// Kind/SceneID/PreviewFilename are set for preview jobs so a restarted server
// (whose preview queue is memory-only) can still recognize an in-flight
// preview and decide whether its output is already stored.
type Progress struct {
	ClientID        string  `json:"client_id"`
	Percent         float64 `json:"percent"`
	OutSeconds      float64 `json:"out_seconds"`
	Duration        float64 `json:"duration"`
	Speed           string  `json:"speed"`
	Kind            string  `json:"kind,omitempty"`
	SceneID         string  `json:"scene_id,omitempty"`
	PreviewFilename string  `json:"preview_filename,omitempty"`
}

// Complete is the body of POST /api/transcoder/jobs/:id/complete.
type Complete struct {
	ClientID   string `json:"client_id"`
	OutputPath string `json:"output_path"`
}

// Fail is the body of POST /api/transcoder/jobs/:id/fail.
type Fail struct {
	ClientID string `json:"client_id"`
	Error    string `json:"error"`
}

// Cancel is the response on progress, complete, fail, and preview upload.
type Cancel struct {
	Cancel bool `json:"cancel"`
}

// SceneFile is the response of GET /api/transcoder/scene/:scene-id/file. It
// carries the file path a transcode job for the scene would be given, so a
// worker can verify its directory mapping and file access with -test-scene
// without queueing any work.
type SceneFile struct {
	SceneID  string `json:"scene_id"`
	FileID   uint   `json:"file_id"`
	Filename string `json:"filename"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
}
