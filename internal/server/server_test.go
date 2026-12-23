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

func TestCloseToTraySettingAndWindowHooks(t *testing.T) {
	cfgDir := filepath.Join(t.TempDir(), "cfg")
	mgr, err := engine.NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	if !mgr.Snapshot().Settings.CloseToTray {
		t.Fatalf("expected fresh Manager to default CloseToTray=true")
	}

	var hideCalls atomic.Int32
	var activateURL atomic.Value
	activateURL.Store("")

	apiSrv := NewServer(mgr, ui.StaticFS(), PlatformHooks{
		HideWindow: func() {
			hideCalls.Add(1)
		},
		ActivateWindow: func(u string) {
			activateURL.Store(u)
		},
	}, "127.0.0.1:0")
	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// Disable CloseToTray via PUT /api/settings
	s := mgr.Snapshot().Settings
	s.CloseToTray = false
	body, _ := json.Marshal(s)
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/settings", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/settings failed: err=%v resp=%+v", err, resp)
	}
	_ = resp.Body.Close()

	// Verify window hide and activate hooks
	hideResp, err := http.Post(ts.URL+"/api/window/hide", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil || hideResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/window/hide failed: err=%v resp=%+v", err, hideResp)
	}
	_ = hideResp.Body.Close()
	if hideCalls.Load() != 1 {
		t.Fatalf("expected HideWindow called once, got %d", hideCalls.Load())
	}

	actResp, err := http.Post(ts.URL+"/api/window/activate", "application/json", bytes.NewReader([]byte(`{"url":"https://example.com/file.zip"}`)))
	if err != nil || actResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/window/activate failed: err=%v resp=%+v", err, actResp)
	}
	_ = actResp.Body.Close()
	if got := activateURL.Load().(string); got != "https://example.com/file.zip" {
		t.Fatalf("expected ActivateWindow URL https://example.com/file.zip, got %q", got)
	}

	// Shut down and reload from disk; CloseToTray=false must persist under state v2
	mgr.Shutdown()

	mgr2, err := engine.NewManager(cfgDir)
	if err != nil {
		t.Fatalf("reload NewManager: %v", err)
	}
	defer mgr2.Shutdown()

	if mgr2.Snapshot().Settings.CloseToTray {
		t.Fatalf("expected CloseToTray=false to persist across restart")
	}
}

func TestUpdateEndpoints(t *testing.T) {
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"tag_name": "v8.5.0",
			"name":     "HyperIDM v8.5.0",
			"body":     "Changelog entry",
			"html_url": "https://github.com/MO-Abdellatif07/hyperidm/releases/tag/v8.5.0",
			"assets": []map[string]interface{}{
				{"name": "HyperIDM-Setup.exe", "size": 12345, "browser_download_url": "https://example.com/HyperIDM-Setup.exe"},
				{"name": "hyperidm-linux-amd64", "size": 23456, "browser_download_url": "https://example.com/hyperidm-linux-amd64"},
			},
		})
	}))
	defer ghSrv.Close()

	mgr, err := engine.NewManager(filepath.Join(t.TempDir(), "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()
	mgr.SetUpdateAPIURL(ghSrv.URL)

	apiSrv := NewServer(mgr, ui.StaticFS(), PlatformHooks{}, "127.0.0.1:0")
	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	// Verify /api/health returns engine.AppVersion
	hResp, err := http.Get(ts.URL + "/api/health")
	if err != nil || hResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/health failed: err=%v resp=%+v", err, hResp)
	}
	var health map[string]interface{}
	if err := json.NewDecoder(hResp.Body).Decode(&health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	_ = hResp.Body.Close()
	if health["version"] != engine.AppVersion {
		t.Fatalf("health version = %v, want %s", health["version"], engine.AppVersion)
	}

	// Verify GET /api/updates baseline
	uResp, err := http.Get(ts.URL + "/api/updates")
	if err != nil || uResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/updates failed: err=%v resp=%+v", err, uResp)
	}
	var baseline engine.UpdateCheckResult
	if err := json.NewDecoder(uResp.Body).Decode(&baseline); err != nil {
		t.Fatalf("decode updates baseline: %v", err)
	}
	_ = uResp.Body.Close()
	if baseline.CurrentVersion != engine.AppVersion {
		t.Fatalf("baseline currentVersion = %q, want %q", baseline.CurrentVersion, engine.AppVersion)
	}

	// Verify POST /api/updates/check detects newer mock release
	cResp, err := http.Post(ts.URL+"/api/updates/check", "application/json", bytes.NewReader([]byte(`{}`)))
	if err != nil || cResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/updates/check failed: err=%v resp=%+v", err, cResp)
	}
	var checked engine.UpdateCheckResult
	if err := json.NewDecoder(cResp.Body).Decode(&checked); err != nil {
		t.Fatalf("decode update check: %v", err)
	}
	_ = cResp.Body.Close()
	if !checked.UpdateAvailable || checked.LatestVersion != "8.5.0" || checked.AssetURL == "" {
		t.Fatalf("unexpected update check result: %+v", checked)
	}
}

func TestPlaylistDownloadsEndpoint(t *testing.T) {
	tmp := t.TempDir()
	mgr, err := engine.NewManager(filepath.Join(tmp, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	s := mgr.Snapshot().Settings
	s.BaseDownloadDir = filepath.Join(tmp, "dl")
	mgr.UpdateSettings(s)

	apiSrv := NewServer(mgr, ui.StaticFS(), PlatformHooks{}, "127.0.0.1:0")
	ts := httptest.NewServer(apiSrv.Handler())
	defer ts.Close()

	body, _ := json.Marshal(map[string]interface{}{
		"playlistTitle":  "Album: Live Sessions",
		"formatId":       "audio-mp3",
		"createSubdir":   true,
		"prefixIndex":    true,
		"startQueue":     false,
		"subtitleLang":   "en",
		"embedSubtitles": true,
		"autoSubtitles":  true,
		"items": []map[string]interface{}{
			{"index": 1, "url": "https://www.youtube.com/watch?v=1", "title": "Episode One", "durationSec": 120},
			{"index": 2, "url": "https://www.youtube.com/watch?v=2", "title": "Episode Two", "durationSec": 180},
			{"index": 3, "url": "https://www.youtube.com/watch?v=3", "title": "Episode Three", "durationSec": 240},
		},
	})
	resp, err := http.Post(ts.URL+"/api/downloads/playlist", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/downloads/playlist: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d", resp.StatusCode)
	}

	var out struct {
		Count   int                    `json:"count"`
		SaveDir string                 `json:"saveDir"`
		Added   []*engine.DownloadTask `json:"added"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode playlist resp: %v", err)
	}
	if out.Count != 3 || len(out.Added) != 3 {
		t.Fatalf("expected 3 added tasks, got %d", out.Count)
	}
	if out.Added[0].FileName != "01 - Episode One.mp3" || out.Added[2].FileName != "03 - Episode Three.mp3" {
		t.Fatalf("unexpected numbered filenames: %s, %s", out.Added[0].FileName, out.Added[2].FileName)
	}
	if out.Added[0].Status != engine.StatusQueued {
		t.Fatalf("expected queued status, got %s", out.Added[0].Status)
	}
	if out.Added[0].FormatID != "audio-mp3" || out.Added[0].Category != "Music" {
		t.Fatalf("unexpected format/category: %s / %s", out.Added[0].FormatID, out.Added[0].Category)
	}
	if out.Added[0].SubtitleLang != "en" || !out.Added[0].EmbedSubtitles || !out.Added[0].AutoSubtitles {
		t.Fatalf("expected subtitle options preserved on playlist tasks, got %+v", out.Added[0])
	}
	if !strings.Contains(out.SaveDir, "Music") || !strings.Contains(out.SaveDir, "Album_ Live Sessions") {
		t.Fatalf("expected sanitized Music playlist subdir, got %q", out.SaveDir)
	}
}
