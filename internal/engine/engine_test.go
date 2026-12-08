package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
)

func makeDeterministicPayload(size int) ([]byte, string) {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + i/257) & 0xff)
	}
	sum := sha256.Sum256(buf)
	return buf, hex.EncodeToString(sum[:])
}

func serveRangePayload(payload []byte, onServe func(w http.ResponseWriter, r *http.Request, start, end int64) bool) http.HandlerFunc {
	total := int64(len(payload))
	return func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" {
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}

		spec := strings.TrimPrefix(rangeHdr, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		if len(parts) != 2 {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start, err1 := strconv.ParseInt(parts[0], 10, 64)
		var end int64
		if parts[1] == "" {
			end = total - 1
		} else {
			var err2 error
			end, err2 = strconv.ParseInt(parts[1], 10, 64)
			if err2 != nil {
				http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
				return
			}
		}
		if err1 != nil || start < 0 || start >= total || end < start {
			http.Error(w, "bad range", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}

		if onServe != nil && !onServe(w, r, start, end) {
			return
		}

		slice := payload[start : end+1]
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		w.WriteHeader(http.StatusPartialContent)
		if r.Method != http.MethodHead {
			_, _ = w.Write(slice)
		}
	}
}

func waitForStatus(t *testing.T, mgr *Manager, id string, target TaskStatus, timeout time.Duration) *DownloadTask {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		task, ok := mgr.GetTask(id)
		if ok && task.Status == target {
			return task
		}
		if ok && task.Status == StatusError && target != StatusError {
			t.Fatalf("task %s entered error state unexpectedly: %s", id, task.Error)
		}
		time.Sleep(25 * time.Millisecond)
	}
	task, _ := mgr.GetTask(id)
	t.Fatalf("timed out waiting for task %s status %s (last=%+v)", id, target, task)
	return nil
}

func fileSHA256(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read file %s: %v", p, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestSegmentedDownloadAndDynamicSplit(t *testing.T) {
	// 6 MB payload with 8 initial connections (768 KB each). Segment starting near 0 streams slowly so fast workers split it!
	payload, expectedSum := makeDeterministicPayload(6 * 1024 * 1024)
	total := int64(len(payload))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" || rangeHdr == "bytes=0-0" {
			serveRangePayload(payload, nil)(w, r)
			return
		}
		spec := strings.TrimPrefix(rangeHdr, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= total {
			end = total - 1
		}

		// Throttle initial segment at offset 0 (except 0-0 probe) so workers steal half of it
		if start == 0 && end > 1000 {
			slice := payload[start : end+1]
			w.Header().Set("Accept-Ranges", "bytes")
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
			w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
			w.WriteHeader(http.StatusPartialContent)
			flusher, _ := w.(http.Flusher)
			for off := 0; off < len(slice); off += 32 * 1024 {
				stop := off + 32*1024
				if stop > len(slice) {
					stop = len(slice)
				}
				if _, err := w.Write(slice[off:stop]); err != nil {
					return
				}
				if flusher != nil {
					flusher.Flush()
				}
				time.Sleep(35 * time.Millisecond)
			}
			return
		}
		serveRangePayload(payload, nil)(w, r)
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmpDir, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	saveDir := filepath.Join(tmpDir, "dl")
	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:              srv.URL + "/ubuntu-sample.iso",
		SaveDir:          saveDir,
		MaxConnections:   8,
		ExpectedChecksum: expectedSum,
		ChecksumAlgo:     "sha256",
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 20*time.Second)
	if len(done.Segments) <= 8 {
		t.Fatalf("expected dynamic segment split (>8 segments), got %d", len(done.Segments))
	}
	if done.ChecksumVerified == nil || !*done.ChecksumVerified {
		t.Fatalf("expected checksum verified true, got %v", done.ChecksumVerified)
	}
	if got := fileSHA256(t, done.TargetPath); got != expectedSum {
		t.Fatalf("SHA256 mismatch: got %s want %s", got, expectedSum)
	}
}

func TestPauseAndResumeAcrossRestart(t *testing.T) {
	payload, expectedSum := makeDeterministicPayload(2 * 1024 * 1024)
	total := int64(len(payload))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" || rangeHdr == "bytes=0-0" {
			serveRangePayload(payload, nil)(w, r)
			return
		}
		spec := strings.TrimPrefix(rangeHdr, "bytes=")
		parts := strings.SplitN(spec, "-", 2)
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if end >= total {
			end = total - 1
		}
		slice := payload[start : end+1]
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
		w.WriteHeader(http.StatusPartialContent)
		flusher, _ := w.(http.Flusher)
		for off := 0; off < len(slice); off += 32 * 1024 {
			stop := off + 32*1024
			if stop > len(slice) {
				stop = len(slice)
			}
			if _, err := w.Write(slice[off:stop]); err != nil {
				return
			}
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	cfgDir := filepath.Join(tmpDir, "cfg")
	saveDir := filepath.Join(tmpDir, "dl")

	mgr1, err := NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager 1: %v", err)
	}

	task, err := mgr1.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/video-clip.mp4",
		SaveDir:        saveDir,
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := mgr1.GetTask(task.ID)
		if cur.Downloaded >= 256*1024 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := mgr1.PauseTask(task.ID); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	pausedTask, _ := mgr1.GetTask(task.ID)
	if pausedTask.Downloaded == 0 || pausedTask.Downloaded >= total {
		t.Fatalf("expected partial progress on pause, got %d/%d", pausedTask.Downloaded, total)
	}
	mgr1.Shutdown()

	// Instantiate fresh Manager reading state.json + .part file
	mgr2, err := NewManager(cfgDir)
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	defer mgr2.Shutdown()

	restored, ok := mgr2.GetTask(task.ID)
	if !ok || restored.Status != StatusPaused || restored.Downloaded == 0 {
		t.Fatalf("unexpected restored state: ok=%v task=%+v", ok, restored)
	}

	if err := mgr2.ResumeTask(task.ID); err != nil {
		t.Fatalf("ResumeTask: %v", err)
	}
	done := waitForStatus(t, mgr2, task.ID, StatusCompleted, 15*time.Second)
	if got := fileSHA256(t, done.TargetPath); got != expectedSum {
		t.Fatalf("SHA256 mismatch after restart resume: got %s want %s", got, expectedSum)
	}
}

func TestNonRangeSingleStreamFallback(t *testing.T) {
	payload, expectedSum := makeDeterministicPayload(512 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmpDir, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/stream.bin",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		MaxConnections: 8,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	if done.AcceptRanges {
		t.Fatalf("expected AcceptRanges=false for 200 OK server")
	}
	if len(done.Segments) != 1 {
		t.Fatalf("expected 1 segment, got %d", len(done.Segments))
	}
	if got := fileSHA256(t, done.TargetPath); got != expectedSum {
		t.Fatalf("SHA256 mismatch: got %s want %s", got, expectedSum)
	}
}

func TestRefreshDownloadAddress(t *testing.T) {
	payload, expectedSum := makeDeterministicPayload(1024 * 1024)
	var expireOldURL atomic.Bool
	var sawFreshCookie atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/old.zip":
			if expireOldURL.Load() {
				http.Error(w, "expired signed URL", http.StatusForbidden)
				return
			}
			serveRangePayload(payload, func(w http.ResponseWriter, r *http.Request, start, end int64) bool {
				if r.Header.Get("Range") == "bytes=0-0" {
					return true
				}
				// Slow stream so we can pause cleanly
				slice := payload[start : end+1]
				w.Header().Set("Accept-Ranges", "bytes")
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
				w.Header().Set("Content-Length", strconv.Itoa(len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				flusher, _ := w.(http.Flusher)
				for off := 0; off < len(slice); off += 32 * 1024 {
					stop := off + 32*1024
					if stop > len(slice) {
						stop = len(slice)
					}
					_, _ = w.Write(slice[off:stop])
					if flusher != nil {
						flusher.Flush()
					}
					time.Sleep(25 * time.Millisecond)
				}
				return false
			})(w, r)

		case "/fresh.zip":
			if strings.Contains(r.Header.Get("Cookie"), "token=fresh123") {
				sawFreshCookie.Store(true)
			}
			serveRangePayload(payload, nil)(w, r)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmpDir, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/old.zip",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		cur, _ := mgr.GetTask(task.ID)
		if cur.Downloaded >= 128*1024 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := mgr.PauseTask(task.ID); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	expireOldURL.Store(true)

	// Resuming old URL should now hit 403 Error
	_ = mgr.ResumeTask(task.ID)
	errored := waitForStatus(t, mgr, task.ID, StatusError, 5*time.Second)
	savedBytes := errored.Downloaded
	if savedBytes == 0 {
		t.Fatalf("expected non-zero downloaded bytes preserved before refresh")
	}

	if _, err := mgr.RefreshTaskURL(task.ID, srv.URL+"/fresh.zip", "token=fresh123", srv.URL, nil, true); err != nil {
		t.Fatalf("RefreshTaskURL: %v", err)
	}

	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	if !sawFreshCookie.Load() {
		t.Fatalf("expected refreshed cookie to be forwarded")
	}
	if got := fileSHA256(t, done.TargetPath); got != expectedSum {
		t.Fatalf("SHA256 mismatch after URL refresh: got %s want %s", got, expectedSum)
	}
}

func TestSpeedLimiterAccuracy(t *testing.T) {
	payload, expectedSum := makeDeterministicPayload(512 * 1024)
	srv := httptest.NewServer(serveRangePayload(payload, nil))
	defer srv.Close()

	tmpDir := t.TempDir()
	mgr, err := NewManager(filepath.Join(tmpDir, "cfg"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Shutdown()

	// Cap at 256 KB/s for 512 KB -> ~1.5s to ~2.0s elapsed
	if err := mgr.SetSpeedLimit(true, 256*1024, ""); err != nil {
		t.Fatalf("SetSpeedLimit: %v", err)
	}

	start := time.Now()
	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/limited.bin",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	elapsed := time.Since(start)
	if elapsed < 1400*time.Millisecond {
		t.Fatalf("speed limiter allowed 512KB download too fast: %v", elapsed)
	}
	if got := fileSHA256(t, done.TargetPath); got != expectedSum {
		t.Fatalf("SHA256 mismatch: got %s want %s", got, expectedSum)
	}
}

func TestBatchWildcardAndSiteGrabber(t *testing.T) {
	urls, err := ExpandBatchPattern("https://example.com/file_[01-05].zip", 0, 0, 0)
	if err != nil {
		t.Fatalf("ExpandBatchPattern numeric: %v", err)
	}
	if len(urls) != 5 || urls[0] != "https://example.com/file_01.zip" || urls[4] != "https://example.com/file_05.zip" {
		t.Fatalf("unexpected numeric batch: %v", urls)
	}

	starURLs, err := ExpandBatchPattern("https://example.com/part-*.rar", 1, 3, 3)
	if err != nil || len(starURLs) != 3 || starURLs[1] != "https://example.com/part-002.rar" {
		t.Fatalf("unexpected star batch: %v err=%v", starURLs, err)
	}

	zipPayload := bytes.Repeat([]byte("Z"), 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>Downloads</title></head><body>
				<a href="/files/archive.zip">Archive</a>
				<video><source src="/media/demo.mp4"></video>
				<audio src="/media/track.mp3"></audio>
				<img src="/img/cover.png" />
			</body></html>`))
		case "/files/archive.zip":
			serveRangePayload(zipPayload, nil)(w, r)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	res, err := GrabSite(context.Background(), srv.URL+"/page.html", GrabOptions{ProbeSizes: true}, srv.Client(), DefaultSettings(t.TempDir()))
	if err != nil {
		t.Fatalf("GrabSite: %v", err)
	}
	if res.Title != "Downloads" || len(res.Items) != 4 {
		t.Fatalf("unexpected grab result: title=%q items=%+v", res.Title, res.Items)
	}

	var foundArchive bool
	for _, it := range res.Items {
		if it.FileName == "archive.zip" && it.Category == "Compressed" && it.Size == 4096 {
			foundArchive = true
		}
	}
	if !foundArchive {
		t.Fatalf("expected archive.zip with probed size 4096, got %+v", res.Items)
	}
}

func TestWindowsFilenameSanitization(t *testing.T) {
	if got := SanitizeWindowsFilename(`CON`); got != "_CON" {
		t.Fatalf("expected _CON, got %q", got)
	}
	if got := SanitizeWindowsFilename(`my:bad*file?.zip.`); got != "my_bad_file_.zip" {
		t.Fatalf("unexpected sanitized filename: %q", got)
	}
}
