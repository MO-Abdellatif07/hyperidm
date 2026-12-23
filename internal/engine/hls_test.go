package engine

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	return append(append([]byte{}, data...), bytes.Repeat([]byte{byte(pad)}, pad)...)
}

func encryptAES128(plaintext, key, iv []byte) []byte {
	block, err := aes.NewCipher(key)
	if err != nil {
		panic(err)
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	out := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(out, padded)
	return out
}

func TestHLSMasterAndInitMapDownload(t *testing.T) {
	initBytes := []byte("FMP4-INIT-HEADER-")
	var segPayloads [][]byte
	var expected bytes.Buffer
	expected.Write(initBytes)
	for i := 0; i < 12; i++ {
		seg := bytes.Repeat([]byte{byte('A' + i)}, 4096)
		segPayloads = append(segPayloads, seg)
		expected.Write(seg)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(`#EXTM3U
#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=640x360
low/index.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=4500000,RESOLUTION=1920x1080,FRAME-RATE=30
hd/index.m3u8
`))
		case "/hd/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			var b strings.Builder
			b.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n#EXT-X-MEDIA-SEQUENCE:0\n")
			b.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
			for i := range segPayloads {
				b.WriteString(fmt.Sprintf("#EXTINF:4.0,\nseg_%d.m4s\n", i))
			}
			b.WriteString("#EXT-X-ENDLIST\n")
			_, _ = w.Write([]byte(b.String()))
		case "/hd/init.mp4":
			_, _ = w.Write(initBytes)
		default:
			var idx int
			if _, err := fmt.Sscanf(r.URL.Path, "/hd/seg_%d.m4s", &idx); err == nil && idx >= 0 && idx < len(segPayloads) {
				_, _ = w.Write(segPayloads[idx])
				return
			}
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

	vp, err := mgr.ProbeVideoStream(context.Background(), VideoProbeRequest{URL: srv.URL + "/master.m3u8"})
	if err != nil {
		t.Fatalf("ProbeVideoStream HLS: %v", err)
	}
	if vp.Protocol != "hls" || len(vp.Formats) != 2 || vp.Formats[0].Height != 1080 {
		t.Fatalf("unexpected HLS probe result: %+v", vp)
	}

	task, err := mgr.AddDownload(context.Background(), AddDownloadRequest{
		URL:            srv.URL + "/master.m3u8",
		FileName:       "hls-test.mp4",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		Protocol:       "hls",
		FormatID:       vp.Formats[0].ID,
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload HLS: %v", err)
	}

	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	got, err := os.ReadFile(done.TargetPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if !bytes.Equal(got, expected.Bytes()) {
		t.Fatalf("HLS merged output mismatch: got %d bytes, want %d bytes", len(got), expected.Len())
	}
}

func TestHLSAES128Decryption(t *testing.T) {
	key := []byte("0123456789abcdef") // 16 bytes
	mediaSeq := uint64(42)

	var plainSegs [][]byte
	var encSegs [][]byte
	var expected bytes.Buffer
	for i := 0; i < 4; i++ {
		plain := []byte(fmt.Sprintf("Encrypted-HLS-Segment-%d-", i))
		plain = append(plain, bytes.Repeat([]byte{byte(i + 1)}, 1000)...)
		plainSegs = append(plainSegs, plain)
		expected.Write(plain)

		iv := make([]byte, aes.BlockSize)
		binary.BigEndian.PutUint64(iv[8:], mediaSeq+uint64(i))
		encSegs = append(encSegs, encryptAES128(plain, key, iv))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/enc.m3u8":
			var b strings.Builder
			b.WriteString("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-MEDIA-SEQUENCE:42\n")
			b.WriteString("#EXT-X-KEY:METHOD=AES-128,URI=\"/key.bin\"\n")
			for i := range encSegs {
				b.WriteString(fmt.Sprintf("#EXTINF:2.0,\nseg_%d.bin\n", i))
			}
			b.WriteString("#EXT-X-ENDLIST\n")
			_, _ = w.Write([]byte(b.String()))
		case "/key.bin":
			_, _ = w.Write(key)
		default:
			var idx int
			if _, err := fmt.Sscanf(r.URL.Path, "/seg_%d.bin", &idx); err == nil && idx >= 0 && idx < len(encSegs) {
				_, _ = w.Write(encSegs[idx])
				return
			}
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
		URL:            srv.URL + "/enc.m3u8",
		FileName:       "enc-video.mp4",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		Protocol:       "hls",
		MaxConnections: 4,
	})
	if err != nil {
		t.Fatalf("AddDownload AES HLS: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	got, err := os.ReadFile(done.TargetPath)
	if err != nil {
		t.Fatalf("read decrypted output: %v", err)
	}
	if !bytes.Equal(got, expected.Bytes()) {
		t.Fatalf("AES-128 decrypted output mismatch: got %d bytes, want %d bytes", len(got), expected.Len())
	}
}

func TestHLSPauseResumeSkipsCachedSegments(t *testing.T) {
	var seg0Hits atomic.Int32
	segData := bytes.Repeat([]byte("S"), 2048)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resume.m3u8":
			var b strings.Builder
			b.WriteString("#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:0\n")
			for i := 0; i < 6; i++ {
				b.WriteString(fmt.Sprintf("#EXTINF:2.0,\nseg_%d.bin\n", i))
			}
			b.WriteString("#EXT-X-ENDLIST\n")
			_, _ = w.Write([]byte(b.String()))
		case "/seg_0.bin":
			seg0Hits.Add(1)
			_, _ = w.Write(segData)
		default:
			if strings.HasPrefix(r.URL.Path, "/seg_") {
				time.Sleep(180 * time.Millisecond)
				_, _ = w.Write(segData)
				return
			}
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
		URL:            srv.URL + "/resume.m3u8",
		FileName:       "resume-hls.mp4",
		SaveDir:        filepath.Join(tmpDir, "dl"),
		Protocol:       "hls",
		MaxConnections: 1,
	})
	if err != nil {
		t.Fatalf("AddDownload: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if seg0Hits.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	if err := mgr.PauseTask(task.ID); err != nil {
		t.Fatalf("PauseTask: %v", err)
	}
	if err := mgr.ResumeTask(task.ID); err != nil {
		t.Fatalf("ResumeTask: %v", err)
	}
	done := waitForStatus(t, mgr, task.ID, StatusCompleted, 10*time.Second)
	if seg0Hits.Load() != 1 {
		t.Fatalf("expected seg_0.bin to be cached and fetched only once, got %d hits", seg0Hits.Load())
	}
	if done.TotalSize != int64(6*len(segData)) {
		t.Fatalf("unexpected total size: got %d want %d", done.TotalSize, 6*len(segData))
	}
}

func TestProtocolClassifierCookiesAndYtDlpProgress(t *testing.T) {
	cases := []struct {
		url  string
		ct   string
		want string
	}{
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", "", "ytdlp"},
		{"https://youtu.be/dQw4w9WgXcQ", "", "ytdlp"},
		{"https://www.tiktok.com/@u/video/123", "", "ytdlp"},
		{"https://cdn.example.com/live/master.m3u8?token=1", "", "hls"},
		{"https://cdn.example.com/stream", "application/vnd.apple.mpegurl", "hls"},
		{"https://cdn.example.com/video/manifest.mpd", "", "dash"},
		{"https://cdn.example.com/stream", "application/dash+xml", "dash"},
		{"https://cdn.example.com/video.ism/manifest", "", "ytdlp"},
		{"rtmp://stream.example.com/app/key", "", "ytdlp"},
		{"https://cdn.example.com/archive.zip", "application/zip", "http"},
	}
	for _, tc := range cases {
		if got := ClassifyURLProtocol(tc.url, tc.ct); got != tc.want {
			t.Fatalf("ClassifyURLProtocol(%q, %q) = %q, want %q", tc.url, tc.ct, got, tc.want)
		}
	}

	cookiePath, err := WriteNetscapeCookiesFile(t.TempDir(), []BrowserCookie{
		{Domain: ".youtube.com", Path: "/", Secure: true, ExpirationDate: 1999999999, Name: "SID", Value: "abc123"},
	}, "", "https://www.youtube.com/watch?v=123")
	if err != nil {
		t.Fatalf("WriteNetscapeCookiesFile: %v", err)
	}
	defer os.Remove(cookiePath)
	raw, err := os.ReadFile(cookiePath)
	if err != nil || !strings.Contains(string(raw), ".youtube.com\tTRUE\t/\tTRUE\t1999999999\tSID\tabc123") {
		t.Fatalf("unexpected cookies.txt content: %q err=%v", string(raw), err)
	}

	p, ok := parseYtDlpProgress("HYPERIDM|1048576|4194304|NA|524288.5|6.0|3|12")
	if !ok || p.Downloaded != 1048576 || p.Total != 4194304 || p.SpeedBPS != 524288 || p.ETASec != 6 || p.FragIdx != 3 || p.FragCount != 12 {
		t.Fatalf("unexpected parseYtDlpProgress: ok=%v p=%+v", ok, p)
	}
}
