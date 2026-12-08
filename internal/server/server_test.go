package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hyperidm/internal/engine"
	"hyperidm/internal/ui"
)

func TestExtensionInterceptAndRESTAPI(t *testing.T) {
	payload := bytes.Repeat([]byte("HyperIDM-Payload-"), 16384) // ~278 KB
	sum := sha256.Sum256(payload)
	expectedSHA := hex.EncodeToString(sum[:])

	var sawAuthCookie atomic.Bool
	var sawReferer atomic.Bool

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/protected/installer.exe":
			if strings.Contains(r.Header.Get("Cookie"), "session=xyz789") {
				sawAuthCookie.Store(true)
			}
			if r.Header.Get("Referer") == "https://portal.example.com/downloads" {
				sawReferer.Store(true)
			}
			w.Header().Set("Accept-Ranges", "bytes")
			if rangeHdr := r.Header.Get("Range"); rangeHdr != "" {
				spec := strings.TrimPrefix(rangeHdr, "bytes=")
				parts := strings.SplitN(spec, "-", 2)
				start, _ := strconv.ParseInt(parts[0], 10, 64)
				end, _ := strconv.ParseInt(parts[1], 10, 64)
				if end >= int64(len(payload)) {
					end = int64(len(payload)) - 1
				}
				slice := payload[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(slice)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)

		case "/index.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><title>Test</title><a href="/protected/installer.exe">Installer</a></html>`))

		default:
			http.NotFound(w, r)
		}
	}))
	defer originSrv.Close()

	tmpDir := t.TempDir()
	mgr, err := engine.NewManager(filepath.Join(tmpDir, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	// Disable interactive modal popup so /api/ext/intercept starts download immediately
	snap := mgr.Snapshot()
	s := snap.Settings
	s.BaseDownloadDir = filepath.Join(tmpDir, "dl")
	s.AutoShowDialogOnIntercept = false
	mgr.UpdateSettings(s)

	apiSrv := NewServer(mgr, ui.StaticFS(), PlatformHooks{}, "127.0.0.1:0")
	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// 1. Health & UI SPA check
	resp, err := http.Get(ts.URL + "/api/health")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("health check failed: err=%v resp=%+v", err, resp)
	}
	_ = resp.Body.Close()

	uiResp, err := http.Get(ts.URL + "/")
	if err != nil || uiResp.StatusCode != 200 {
		t.Fatalf("embedded UI check failed: err=%v resp=%+v", err, uiResp)
	}
	_ = uiResp.Body.Close()

	// 2. Extension intercept API with cookies & referer
	interceptBody, _ := json.Marshal(map[string]interface{}{
		"url":      originSrv.URL + "/protected/installer.exe",
		"fileName": "installer.exe",
		"cookies":  "session=xyz789",
		"referer":  "https://portal.example.com/downloads",
	})
	extResp, err := http.Post(ts.URL+"/api/ext/intercept", "application/json", bytes.NewReader(interceptBody))
	if err != nil {
		t.Fatalf("POST /api/ext/intercept: %v", err)
	}
	defer extResp.Body.Close()
	if extResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /api/ext/intercept, got %d", extResp.StatusCode)
	}

	var extOut struct {
		Accepted bool                 `json:"accepted"`
		Task     *engine.DownloadTask `json:"task"`
	}
	if err := json.NewDecoder(extResp.Body).Decode(&extOut); err != nil {
		t.Fatalf("decode intercept resp: %v", err)
	}
	if !extOut.Accepted || extOut.Task == nil {
		t.Fatalf("expected accepted=true with task, got %+v", extOut)
	}

	// Wait for completion
	deadline := time.Now().Add(10 * time.Second)
	var completed *engine.DownloadTask
	for time.Now().Before(deadline) {
		cur, ok := mgr.GetTask(extOut.Task.ID)
		if ok && cur.Status == engine.StatusCompleted {
			completed = cur
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if completed == nil {
		t.Fatalf("intercepted download did not complete in time")
	}
	if !sawAuthCookie.Load() || !sawReferer.Load() {
		t.Fatalf("expected origin to receive forwarded cookies (%v) and referer (%v)", sawAuthCookie.Load(), sawReferer.Load())
	}
	if completed.ComputedSHA256 != expectedSHA {
		t.Fatalf("SHA256 mismatch: got %s want %s", completed.ComputedSHA256, expectedSHA)
	}
	if completed.Category != "Programs" {
		t.Fatalf("expected category Programs for .exe, got %s", completed.Category)
	}

	// 3. Delete with deleteFile=true removes disk artifact
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/downloads/"+completed.ID+"?deleteFile=true", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil || delResp.StatusCode != 200 {
		t.Fatalf("DELETE download failed: err=%v resp=%+v", err, delResp)
	}
	_ = delResp.Body.Close()

	if _, statErr := os.Stat(completed.TargetPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected target file %s to be deleted", completed.TargetPath)
	}
}
