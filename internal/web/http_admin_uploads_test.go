package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdminUploadsInProgress(t *testing.T) {
	h := setupActionsHandler(t, nil)

	// No uploads in progress
	rr := adminGet(h, "/admin/uploads", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("Expected %d, got %d. Body: %s", http.StatusOK, rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "No uploads in progress") {
		t.Errorf("Expected the page to say that no uploads are in progress")
	}

	// Start an upload and send half of the body, leaving it in progress
	first := strings.Repeat("a", 512)
	second := strings.Repeat("b", 512)
	pr, pw := io.Pipe()
	req := httptest.NewRequest(http.MethodPost, "/inprogressbin/inprogress.txt", pr)
	req.Header.Set("Content-Length", fmt.Sprintf("%d", len(first)+len(second)))
	uploadDone := make(chan *httptest.ResponseRecorder)
	go func() {
		rr := httptest.NewRecorder()
		h.router.ServeHTTP(rr, req)
		uploadDone <- rr
	}()
	if _, err := pw.Write([]byte(first)); err != nil {
		t.Fatalf("Unable to write the first half of the body: %s", err)
	}

	type Data struct {
		Uploads []UploadInProgress `json:"uploads"`
	}
	var data Data
	deadline := time.Now().Add(5 * time.Second)
	for {
		rr := adminGet(h, "/admin/uploads", "application/json")
		if rr.Code != http.StatusOK {
			t.Fatalf("Expected %d, got %d", http.StatusOK, rr.Code)
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &data); err != nil {
			t.Fatalf("Expected valid JSON: %s", err)
		}
		if len(data.Uploads) == 1 && data.Uploads[0].ReceivedBytes == uint64(len(first)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Timed out waiting for the upload to show as in progress: %+v", data.Uploads)
		}
		time.Sleep(10 * time.Millisecond)
	}

	u := data.Uploads[0]
	if u.Bin != "inprogressbin" {
		t.Errorf("Expected bin inprogressbin, got %q", u.Bin)
	}
	if u.Filename != "inprogress.txt" {
		t.Errorf("Expected filename inprogress.txt, got %q", u.Filename)
	}
	if u.IP != "192.0.2.1" {
		t.Errorf("Expected ip 192.0.2.1, got %q", u.IP)
	}
	if u.TotalBytes != uint64(len(first)+len(second)) {
		t.Errorf("Expected total bytes %d, got %d", len(first)+len(second), u.TotalBytes)
	}
	if u.Percent != 50 {
		t.Errorf("Expected 50 percent completion, got %f", u.Percent)
	}
	if u.TempFile == "" || !strings.HasPrefix(filepath.Base(u.TempFile), "filebin-") {
		t.Errorf("Expected a filebin- temporary file, got %q", u.TempFile)
	}
	if u.Workspace != filepath.Clean(os.TempDir()) {
		t.Errorf("Expected workspace %q, got %q", filepath.Clean(os.TempDir()), u.Workspace)
	}
	if u.BytesPerSecond == 0 {
		t.Errorf("Expected a non-zero average rate")
	}
	if u.Status != uploadStatusReceiving {
		t.Errorf("Expected status %q, got %q", uploadStatusReceiving, u.Status)
	}

	// The HTML page shows the upload
	rr = adminGet(h, "/admin/uploads", "")
	for _, want := range []string{"inprogressbin", "inprogress.txt", "192.0.2.1", "50.0%", uploadStatusReceiving, u.TempFile} {
		if !strings.Contains(rr.Body.String(), want) {
			t.Errorf("Expected the page to contain %q", want)
		}
	}

	// Finish the upload, after which it is no longer in progress
	if _, err := pw.Write([]byte(second)); err != nil {
		t.Fatalf("Unable to write the second half of the body: %s", err)
	}
	_ = pw.Close()
	if rr := <-uploadDone; rr.Code != http.StatusCreated {
		t.Fatalf("Expected upload status %d, got %d. Body: %s", http.StatusCreated, rr.Code, rr.Body.String())
	}
	if uploads := h.uploadsInProgress(); len(uploads) != 0 {
		t.Errorf("Expected no uploads in progress after completion, got %+v", uploads)
	}
}
