package web

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dustin/go-humanize"
)

// Stages an upload in progress passes through, in order.
const (
	uploadStatusValidating = "validating"
	uploadStatusReceiving  = "receiving"
	uploadStatusInspecting = "inspecting"
	uploadStatusPreHook    = "pre-upload hook"
	uploadStatusStoring    = "storing"
	uploadStatusFinalizing = "finalizing"
	uploadStatusPostHook   = "post-upload hook"
)

// activeUpload tracks an upload that is currently being handled, so that
// it can be shown on the admin page of uploads in progress.
type activeUpload struct {
	ip         string
	userAgent  string
	requestID  string
	bin        string
	filename   string
	totalBytes uint64
	startedAt  time.Time

	// receivedBytes is the number of bytes of the request body that are
	// written to the temporary file so far.
	receivedBytes atomic.Uint64
	status        atomic.Value // string
	// tempFile is the path of the temporary file the upload is buffered
	// to, set once it is created.
	tempFile atomic.Value // string
}

// Write counts the bytes received from the client. It is fed the request
// body as it is buffered to disk.
func (u *activeUpload) Write(p []byte) (int, error) {
	u.receivedBytes.Add(uint64(len(p)))
	return len(p), nil
}

func (u *activeUpload) setStatus(status string) {
	u.status.Store(status)
}

func (u *activeUpload) getStatus() string {
	s, _ := u.status.Load().(string)
	return s
}

func (u *activeUpload) setTempFile(path string) {
	u.tempFile.Store(path)
}

func (u *activeUpload) getTempFile() string {
	s, _ := u.tempFile.Load().(string)
	return s
}

// activeUploads is the set of uploads currently being handled.
type activeUploads struct {
	mu      sync.Mutex
	uploads map[*activeUpload]struct{}
}

// trackUpload registers an upload in progress. The returned function
// removes it again and must be called when the upload is done, whatever
// the outcome.
func (h *HTTP) trackUpload(r *http.Request, bin, filename string, totalBytes uint64) (*activeUpload, func()) {
	ip, err := extractIP(r.RemoteAddr)
	if err != nil {
		ip = r.RemoteAddr
	}
	u := &activeUpload{
		ip:         ip,
		userAgent:  r.UserAgent(),
		requestID:  requestID(r),
		bin:        bin,
		filename:   filename,
		totalBytes: totalBytes,
		startedAt:  time.Now(),
	}
	u.setStatus(uploadStatusValidating)

	a := &h.activeUploads
	a.mu.Lock()
	if a.uploads == nil {
		a.uploads = make(map[*activeUpload]struct{})
	}
	a.uploads[u] = struct{}{}
	a.mu.Unlock()

	return u, func() {
		a.mu.Lock()
		delete(a.uploads, u)
		a.mu.Unlock()
	}
}

// UploadInProgress is a snapshot of an upload in progress.
type UploadInProgress struct {
	IP                    string    `json:"ip"`
	UserAgent             string    `json:"user_agent"`
	RequestID             string    `json:"request_id"`
	Bin                   string    `json:"bin"`
	Filename              string    `json:"filename"`
	Status                string    `json:"status"`
	Workspace             string    `json:"workspace"`
	TempFile              string    `json:"temp_file"`
	TotalBytes            uint64    `json:"total_bytes"`
	ReceivedBytes         uint64    `json:"received_bytes"`
	Percent               float64   `json:"percent"`
	StartedAt             time.Time `json:"started_at"`
	DurationSeconds       float64   `json:"duration_seconds"`
	BytesPerSecond        uint64    `json:"bytes_per_second"`
	TotalBytesReadable    string    `json:"-"`
	ReceivedBytesReadable string    `json:"-"`
	DurationReadable      string    `json:"-"`
	RateReadable          string    `json:"-"`
	PercentReadable       string    `json:"-"`
}

// uploadsInProgress returns a snapshot of the uploads in progress, oldest
// first.
func (h *HTTP) uploadsInProgress() []UploadInProgress {
	a := &h.activeUploads
	a.mu.Lock()
	uploads := make([]*activeUpload, 0, len(a.uploads))
	for u := range a.uploads {
		uploads = append(uploads, u)
	}
	a.mu.Unlock()

	now := time.Now()
	out := make([]UploadInProgress, 0, len(uploads))
	for _, u := range uploads {
		received := u.receivedBytes.Load()
		elapsed := now.Sub(u.startedAt)
		tempFile := u.getTempFile()
		v := UploadInProgress{
			IP:                    u.ip,
			UserAgent:             u.userAgent,
			RequestID:             u.requestID,
			Bin:                   u.bin,
			Filename:              u.filename,
			Status:                u.getStatus(),
			TempFile:              tempFile,
			TotalBytes:            u.totalBytes,
			ReceivedBytes:         received,
			StartedAt:             u.startedAt,
			DurationSeconds:       elapsed.Seconds(),
			TotalBytesReadable:    humanize.Bytes(u.totalBytes),
			ReceivedBytesReadable: humanize.Bytes(received),
			DurationReadable:      elapsed.Truncate(time.Second).String(),
		}
		if tempFile != "" {
			// The temporary file is created directly in the workspace
			// directory.
			v.Workspace = filepath.Dir(tempFile)
		}
		if u.totalBytes > 0 {
			v.Percent = float64(received) / float64(u.totalBytes) * 100
			v.PercentReadable = fmt.Sprintf("%.1f%%", v.Percent)
		}
		// The average rate since the upload started.
		if elapsed > 0 {
			v.BytesPerSecond = uint64(float64(received) / elapsed.Seconds())
			v.RateReadable = humanize.Bytes(v.BytesPerSecond) + "/s"
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	return out
}

func (h *HTTP) viewAdminUploadsInProgress(w http.ResponseWriter, r *http.Request) {
	type Data struct {
		Page       string             `json:"-"`
		Uploads    []UploadInProgress `json:"uploads"`
		TotalBytes uint64             `json:"total_bytes"`
		Readable   string             `json:"-"`
	}

	data := Data{
		Page:    "uploads_in_progress",
		Uploads: h.uploadsInProgress(),
	}
	for _, u := range data.Uploads {
		data.TotalBytes += u.TotalBytes
	}
	data.Readable = humanize.Bytes(data.TotalBytes)

	if r.Header.Get("accept") == "application/json" {
		w.Header().Set("Content-Type", "application/json")
		out, err := json.MarshalIndent(data, "", "    ")
		if err != nil {
			slog.Error("failed to parse json", "error", err)
			http.Error(w, "Errno 805", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(200)
		_, _ = w.Write(out)
		return
	}

	if err := h.renderTemplate(w, "admin_uploads_in_progress", data); err != nil {
		slog.Error("failed to execute template", "error", err)
		http.Error(w, "Errno 806", http.StatusInternalServerError)
		return
	}
}
